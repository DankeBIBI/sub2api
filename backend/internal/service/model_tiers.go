package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
)

// modelTiersSettingKey 是模型档位配置在 settings 表里的键。
const modelTiersSettingKey = "gateway.model_tiers"

// modelTiersCacheTTL 是档位配置的本地缓存时长。
// 多副本部署下没有失效广播，只能靠 TTL：太长则改配置迟迟不生效，
// 太短则 /v1/models 频繁打库。60s 是两者之间的常规取值。
const modelTiersCacheTTL = 60 * time.Second

// ModelTiers 描述一个模型对外允许的参数档位。
//
// 为什么要做成「配置」而不是写死：dola 上游并不通过任何接口声明
// 「这个模型支持哪些时长 / 画幅 / 参考图模式」，这些是我们从 06 文档实测
// 反推出来的，属于**尽力而为的默认值**。真实能力会随上游调整而变化，
// 写死就意味着每次上游改能力都要发版。做成配置后，管理员可在后台改。
type ModelTiers struct {
	/** 支持的画幅比例 */
	Ratios []string `json:"ratios"`
	/** 支持的分辨率标签（仅作展示，实际出片尺寸以上游返回为准） */
	Resolutions []string `json:"resolutions"`
	/** 支持的时长档位（秒） */
	Durations []int `json:"durations"`
	/** 参考图模式：none=纯文生视频，image=支持首帧参考图 */
	ReferenceMode string `json:"reference_mode"`
	/** 参考图数量上限，0 表示不支持参考图 */
	MaxReferenceImages int `json:"max_reference_images"`
	/** 参考视频数量上限，0 表示不支持参考视频 */
	MaxVideos int `json:"max_videos"`
	/** 参考音频数量上限，0 表示不支持参考音频 */
	MaxAudios int `json:"max_audios"`
}

// ModelTiersCatalog 是「模型名 → 档位」的映射。
type ModelTiersCatalog map[string]ModelTiers

// 参考图模式的合法取值。
const (
	ModelReferenceModeNone  = "none"
	ModelReferenceModeImage = "image"
)

// builtinModelTiers 是随代码分发的默认档位。
//
// 数值口径 = image2api 的实测记录（dola 网页端抓包 / 06 文档），逐条对齐：
//   - dola-seedance-2.0：上游 chat_ability 只透传 duration=5，
//     所以只给 5s 一档。给多档会让画布渲染出上游根本不认的选项。
//   - 两个模型都只出 720p，且 resolutions 只是价档（不传上游，
//     清晰度由账号档位决定）。
//   - dola 的参考资产上传结构未验证，因此一律 none / 0 ——
//     放开必须在 dola 网页端抓一次真实请求体。
//   - 画幅声明 16:9 / 9:16 / 1:1：06 文档 §6 记录这三个画幅实测均能出片。
//     注意这里只声明**下拉里列出来的**选项；传其它尺寸也会被
//     guessDolaRatioWH 吸附到最接近的声明值后透传（与 image2api 同策略）。
//
// 上游一旦调整能力，这里不会自动跟随，请由管理员在后台校准。
var builtinModelTiers = ModelTiersCatalog{
	"dola-seedance-2.0": {
		Ratios:             DolaRatios,
		Resolutions:        []string{"720p"},
		Durations:          []int{5},
		ReferenceMode:      ModelReferenceModeNone,
		MaxReferenceImages: 0,
	},
	"dola-seedance-2.5": {
		Ratios:             DolaRatios,
		Resolutions:        []string{"720p"},
		Durations:          []int{5, 10, 15, 30},
		ReferenceMode:      ModelReferenceModeNone,
		MaxReferenceImages: 0,
	},
}

// BuiltinModelTiers 返回内置档位的深拷贝。
func BuiltinModelTiers() ModelTiersCatalog {
	out := make(ModelTiersCatalog, len(builtinModelTiers))
	for name, tiers := range builtinModelTiers {
		out[name] = tiers.clone()
	}

	return out
}

// clone 深拷贝档位，避免调用方改到全局内置值。
func (t ModelTiers) clone() ModelTiers {
	clone := t
	clone.Ratios = append([]string(nil), t.Ratios...)
	clone.Resolutions = append([]string(nil), t.Resolutions...)
	clone.Durations = append([]int(nil), t.Durations...)

	return clone
}

// ModelTiersService 读写模型档位配置。
type ModelTiersService struct {
	settings SettingRepository
	// cacheMu 保护下面的缓存字段：/v1/models 是高频只读接口，不能每次都打 settings 表。
	cacheMu sync.RWMutex
	cached  ModelTiersCatalog
	// loadedAt 是上次成功读库的时刻，用于 TTL 判定。
	loadedAt time.Time
	// loaded 区分「还没读过」与「读到的是空目录」两种状态。
	loaded bool
}

// NewModelTiersService 构造模型档位服务。
func NewModelTiersService(settings SettingRepository) *ModelTiersService {
	return &ModelTiersService{
		settings: settings,
		cached:   BuiltinModelTiers(),
	}
}

// GetCatalog 返回生效中的完整档位目录（内置 + 管理员覆盖）。
//
// 读取失败时回落到内置档位而不是报错：档位是展示/校验用的辅助信息，
// 配置读不出来不该让整个 /v1/models 挂掉。
func (s *ModelTiersService) GetCatalog(ctx context.Context) ModelTiersCatalog {
	s.cacheMu.RLock()
	// TTL 失效而不是永久缓存：多副本部署下管理员改配置后，其它实例
	// 必须能在 1 分钟内看到新值，不能只能靠重启生效。
	if s.loaded && time.Since(s.loadedAt) < modelTiersCacheTTL {
		catalog := s.cached
		s.cacheMu.RUnlock()

		return cloneCatalog(catalog)
	}
	s.cacheMu.RUnlock()

	catalog := BuiltinModelTiers()

	raw, err := s.settings.GetValue(ctx, modelTiersSettingKey)
	if err != nil {
		// 读失败**不置 loaded**：否则 DB 抖动一次会让该进程终身使用内置档位。
		// 保持未加载状态让下次请求重试。
		slog.Warn("model_tiers: 读取配置失败，回落内置档位", "err", err)

		s.cacheMu.RLock()
		stale := s.cached
		s.cacheMu.RUnlock()

		if s.hasLoaded() {
			return cloneCatalog(stale)
		}

		return cloneCatalog(catalog)
	}

	if strings.TrimSpace(raw) != "" {
		overrides := ModelTiersCatalog{}
		if err := json.Unmarshal([]byte(raw), &overrides); err != nil {
			slog.Warn("model_tiers: 配置解析失败，回落内置档位", "err", err)
		} else {
			for name, tiers := range overrides {
				catalog[name] = tiers
			}
		}
	}

	s.storeCache(catalog)

	return cloneCatalog(catalog)
}

// hasLoaded 判断是否已有可用缓存（避免读锁嵌套）。
func (s *ModelTiersService) hasLoaded() bool {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()

	return s.loaded
}

// storeCache 写入内存缓存并打上时间戳。
func (s *ModelTiersService) storeCache(catalog ModelTiersCatalog) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()

	s.cached = catalog
	s.loaded = true
	s.loadedAt = time.Now()
}

// GetTiers 返回单个模型的档位。
//
// 模型未登记时返回一个「宽松但明确」的默认值：允许 16:9/9:16/1:1 与 5-30s。
// 这里不能返回零值 —— 零值会让前端拿到空档位而无法发起任何请求。
func (s *ModelTiersService) GetTiers(ctx context.Context, model string) ModelTiers {
	catalog := s.GetCatalog(ctx)
	if tiers, ok := catalog[model]; ok {
		return tiers
	}

	// 兜底只放行**已登记 dola 模型**实际支持的档位。
	// 比例给全量：上游能处理 9:16 / 1:1（见 DolaRatios），
	// 只给 16:9 会让竖屏需求在前端就选不到。
	// 时长同样放宽到 5-30s 覆盖两个模型的全档位。
	return ModelTiers{
		Ratios:             DolaRatios,
		Durations:          []int{5, 10, 15, 30},
		ReferenceMode:      ModelReferenceModeNone,
		MaxReferenceImages: 0,
	}
}

// SetCatalog 覆盖写入管理员自定义档位（只存覆盖项，不落内置默认值）。
func (s *ModelTiersService) SetCatalog(ctx context.Context, catalog ModelTiersCatalog) error {
	normalized := make(ModelTiersCatalog, len(catalog))
	for name, tiers := range catalog {
		key := strings.TrimSpace(name)
		if key == "" {
			continue
		}
		normalized[key] = normalizeModelTiers(tiers)
	}

	// 排序后序列化：配置表存的是文本行，没有稳定顺序会导致每次保存都产生 diff。
	payload, err := json.Marshal(normalized)
	if err != nil {
		return err
	}

	if err := s.settings.Set(ctx, modelTiersSettingKey, string(payload)); err != nil {
		return err
	}

	merged := BuiltinModelTiers()
	for name, tiers := range normalized {
		merged[name] = tiers
	}
	s.storeCache(merged)

	return nil
}

// normalizeModelTiers 归一管理员输入。
//
// 归一而不是校验报错的原因：档位是运营配置，写错时「就近修正」比
// 整个保存被拒更有用 —— 前端会立刻按修正后的档位渲染，不会带着脏数据继续。
func normalizeModelTiers(tiers ModelTiers) ModelTiers {
	out := tiers.clone()

	if out.Ratios == nil {
		out.Ratios = []string{}
	}
	if out.Resolutions == nil {
		out.Resolutions = []string{}
	}
	if out.Durations == nil {
		out.Durations = []int{}
	}

	sort.Strings(out.Ratios)
	sort.Strings(out.Resolutions)
	sort.Ints(out.Durations)

	switch out.ReferenceMode {
	case ModelReferenceModeImage, ModelReferenceModeNone:
	default:
		out.ReferenceMode = ModelReferenceModeNone
	}

	if out.MaxReferenceImages < 0 {
		out.MaxReferenceImages = 0
	}
	if out.ReferenceMode == ModelReferenceModeNone {
		// 不支持参考图却填了数量上限，属于自相矛盾的配置。
		out.MaxReferenceImages = 0
	}

	return out
}

// cloneCatalog 深拷贝整个目录。
func cloneCatalog(catalog ModelTiersCatalog) ModelTiersCatalog {
	out := make(ModelTiersCatalog, len(catalog))
	for name, tiers := range catalog {
		out[name] = tiers.clone()
	}

	return out
}
