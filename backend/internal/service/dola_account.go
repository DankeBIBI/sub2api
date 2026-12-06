package service

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
)

// dola 账号凭据键。
//
// dola 不是 API Key 平台：鉴权靠浏览器 cookie 里的登录态字段，
// 且必须与一组「设备指纹」三元/四元组绑定使用（见 06 文档 §4.1 / §4.3）。
// 任一字段缺失都会退化成访客态，表现为提交成功但永远拿不到产物。
const (
	dolaCredentialCookie   = "cookie"
	dolaCredentialDeviceID = "device_id"
	dolaCredentialWebID    = "web_id"
	dolaCredentialTeaUUID  = "tea_uuid"
	dolaCredentialWebTabID = "web_tab_id"
	// region 是区域码，默认 HK（dola 是海外站点，走国内出口会被风控）。
	dolaCredentialRegion   = "region"
	dolaDefaultRegion      = "HK"
	dolaCredentialProxyURL = "proxy_url"
	// dolaCredentialRiskState 记录导入时判定的风控态。
	// 存在凭据里而不是 extra：它属于「cookie 本身的属性」，
	// 换 cookie 时应一并刷新。
	dolaCredentialRiskState = "dola_risk_state"
	// dolaCredentialRiskNote 是风控态的人话说明。
	dolaCredentialRiskNote = "dola_risk_note"
)

// dola 的每日额度是**账号级共享点池**，不是每个模型各有一份次数。
//
// 依据是 06 文档 §3.1 / §3.2 的实测输出（同一份干净 cookie、同一天、连续两次）：
//
//	§3.1  5s  seedance_v2.0 → 剩余额度 3   → 扣了 1 点
//	§3.2  30s seedance_v2.5 → 剩余额度 1   → 扣了 2 点（§3.2 标题亦写明「消耗 2 额度」）
//
// 4 − 1 − 2 = 1，两条记录严丝合缝，说明起始就是一个 4 点的池子被两次生成
// 依次扣减，而不是「2.0 每天 4 次 + 2.5 每天 2 次」两个互不相干的桶。
//
// **曾经按独立桶建模（2.0 给 4、2.5 给 2，合计 6 次）是错的**，而且失败方向
// 很坏：系统会放行 6 个任务，上游只有 4 点，于是第 3 个任务开始就是
// completion 0 秒被拒（710022002）—— 用户的稀缺额度被拿去撞墙，
// 而本地已经扣了账、落了任务行、可能还计了费。
const (
	// DolaDailyPoints 是单账号单日的共享额度点数（UTC 日重置）。
	DolaDailyPoints = 4
	// DolaPointCostSeedance20 是 2.0 每生成一条视频消耗的点数。
	DolaPointCostSeedance20 = 1
	// DolaPointCostSeedance25 是 2.5 每生成一条视频消耗的点数。
	DolaPointCostSeedance25 = 2
)

// IsDola 判断账号是否属于 dola 平台。
func (a *Account) IsDola() bool {
	return a != nil && a.Platform == PlatformDola
}

// GetDolaCookie 取出账号的 dola 登录 cookie。
func (a *Account) GetDolaCookie() string {
	if !a.IsDola() {
		return ""
	}

	return strings.TrimSpace(a.GetCredential(dolaCredentialCookie))
}

// GetDolaProxyURL 取出账号级代理（dola 需海外出口，多数部署必须配）。
func (a *Account) GetDolaProxyURL() string {
	if !a.IsDola() {
		return ""
	}

	return strings.TrimSpace(a.GetCredential(dolaCredentialProxyURL))
}

// DolaDevice 取出账号的设备指纹。
//
// 第二个返回值为 false 表示指纹不完整，此时直接判定该账号不可用于生成：
// 缺失字段会让上游按新设备处理，同一 cookie 反复换设备会直接触发风控。
func (a *Account) DolaDevice() (dola.Device, bool) {
	if !a.IsDola() {
		return dola.Device{}, false
	}

	region := strings.TrimSpace(a.GetCredential(dolaCredentialRegion))
	if region == "" {
		region = dolaDefaultRegion
	}

	device := dola.Device{
		DeviceID: strings.TrimSpace(a.GetCredential(dolaCredentialDeviceID)),
		WebID:    strings.TrimSpace(a.GetCredential(dolaCredentialWebID)),
		TeaUUID:  strings.TrimSpace(a.GetCredential(dolaCredentialTeaUUID)),
		WebTabID: strings.TrimSpace(a.GetCredential(dolaCredentialWebTabID)),
		Region:   region,
	}

	return device, dola.DeviceComplete(device)
}

// DolaCookieRisk 探测 cookie 是否处于「登录探针能过但生成必被拒」的风控态。
//
// 依据 06 文档 §4.2：passport_auth_status_ss 的第二段为空即代表风控，
// 这种 cookie 不要浪费一次提交去试错，直接在调度阶段跳过。
func (a *Account) DolaCookieRisk() dola.DolaCookieRiskState {
	state, _ := dola.DolaCookieRisk(a.GetDolaCookie())

	return state
}

// dolaRequiredCookieFields 是出片必需的登录态 cookie 字段（06 文档 §4.1）。
//
// 缺任何一个，上游都会退化成访客态：SSE 能返回一段话，但永远不会出现
// creation 块，表现为「任务永远 in_progress」。所以在调度阶段就要卡掉。
var dolaRequiredCookieFields = []string{
	"sessionid",
	"sid_guard",
	"sessionid_ss",
	"passport_auth_status_ss",
	"uid_tt_ss",
	"odin_tt",
}

// dolaCookieFieldsMissing 返回缺失的必填 cookie 字段名，供后台展示。
func dolaCookieFieldsMissing(cookie string) []string {
	lower := strings.ToLower(cookie)
	missing := make([]string, 0, len(dolaRequiredCookieFields))
	for _, field := range dolaRequiredCookieFields {
		if !strings.Contains(lower, field+"=") {
			missing = append(missing, field)
		}
	}

	return missing
}

// DolaCookieReady 判断 cookie 能否真正出片。
//
// 两个维度缺一不可：
//  1. §4.1 的登录态字段齐全（否则退化为游客）
//  2. §4.2 不处于风控态（否则登录探针会过但生成必被拒）
//
// oauth_token / oauth_token_v2 不在硬性列表里：实测部分会话不带也能出片，
// 强制要求会误杀可用的 cookie。
func (a *Account) DolaCookieReady() bool {
	if !a.IsDola() {
		return false
	}

	cookie := a.GetDolaCookie()
	if !dola.IsDolaCookie(cookie) {
		return false
	}

	if len(dolaCookieFieldsMissing(cookie)) > 0 {
		return false
	}

	// 风控态 cookie 直接判死：它在探测阶段完全正常，只有真正提交才会暴露问题。
	if a.DolaCookieRisk() == dola.DolaRiskControlled {
		return false
	}

	return true
}

// DolaModel 是 dola 平台对外暴露的一条模型。
type DolaModel struct {
	/** 对外模型名，客户端 /v1/videos 传的就是它 */
	Model string `json:"model"`
	/** 上游键，提交时使用 */
	UpstreamModel string `json:"upstream_model"`
	/** 展示名 */
	DisplayName string `json:"display_name"`
	/** 支持的画幅 */
	Ratios []string `json:"ratios"`
	/** 单次最长时长（秒） */
	MaxDurationSeconds int `json:"max_duration_seconds"`
	/**
	 * 单账号单日「全部点数都砸给这个模型」时最多能生成几条。
	 * 由共享池推导：DolaDailyPoints ÷ 该模型点数成本。
	 * 2.0 → 4÷1 = 4 条；2.5 → 4÷2 = 2 条。
	 * 注意这是**上限**而非独立配额：混用两个模型时按点数互相挤占。
	 */
	DailyLimit int `json:"daily_limit"`
	/** 单次生成消耗的点数。 */
	PointCost int `json:"point_cost"`
}

// dolaModelCatalog 是 dola 平台支持的全部模型。
//
// 数值口径 = image2api 的实测记录：
//   - 画幅见 DolaRatios（16:9 / 9:16 / 1:1，06 文档 §6 实测）
//   - 2.0 单次上限 5s（上游 chat_ability 只透传 duration=5）
//   - 2.5 单次上限 30s（4 档：5/10/15/30）
//
// 档位（可选时长、分辨率、参考图模式）不在此处硬编码，
// 由 model_tiers 配置下发，后台可改。
var dolaModelCatalog = []DolaModel{
	{
		Model:              "dola-seedance-2.0",
		UpstreamModel:      dola.ModelSeedance,
		DisplayName:        "Dola Seedance 2.0",
		Ratios:             DolaRatios,
		MaxDurationSeconds: 5,
		PointCost:          DolaPointCostSeedance20,
		DailyLimit:         DolaDailyPoints / DolaPointCostSeedance20,
	},
	{
		Model:              "dola-seedance-2.5",
		UpstreamModel:      dola.ModelSeedance25,
		DisplayName:        "Dola Seedance 2.5",
		Ratios:             DolaRatios,
		MaxDurationSeconds: 30,
		PointCost:          DolaPointCostSeedance25,
		DailyLimit:         DolaDailyPoints / DolaPointCostSeedance25,
	},
}

// ValidateDolaCredentials 校验 dola 账号凭据是否完整。
//
// 为什么要单独校验：dola 的失败是**静默**的。cookie 缺字段会退化成访客态，
// 账号依然「登录正常、探测通过」，但生成永远拿不到产物（表现为任务一直
// in_progress）。入库前拦住，管理员能第一时间知道自己漏了哪一项。
//
// 不校验 cookie 内部格式：格式判断会把「字段齐全但顺序不同」误杀，
// 而真正的可用性判断已经由 DolaCookieReady 负责。
func ValidateDolaCredentials(credentials map[string]any) error {
	if len(credentials) == 0 {
		return errors.New("dola: 凭据不能为空")
	}

	readField := func(key string) string {
		value, ok := credentials[key]
		if !ok || value == nil {
			return ""
		}
		text, ok := value.(string)
		if !ok {
			return ""
		}

		return strings.TrimSpace(text)
	}

	cookie := readField(dolaCredentialCookie)
	if cookie == "" {
		return errors.New("dola: 缺少 cookie")
	}

	if !dola.IsDolaCookie(cookie) {
		return errors.New("dola: cookie 不是有效的登录态（缺 sessionid 或 sid_guard）")
	}

	if missing := dolaCookieFieldsMissing(cookie); len(missing) > 0 {
		return fmt.Errorf("dola: cookie 缺少必需字段：%s", strings.Join(missing, ", "))
	}

	// 风控态 cookie 能登录但生成必被拒，提前告知，避免建完号才发现。
	if state, _ := dola.DolaCookieRisk(cookie); state == dola.DolaRiskControlled {
		return errors.New("dola: cookie 处于风控态（passport_auth_status_ss 第二段为空），请在浏览器重新登录后重新复制")
	}

	for _, key := range []string{dolaCredentialDeviceID, dolaCredentialWebID, dolaCredentialTeaUUID, dolaCredentialWebTabID} {
		if readField(key) == "" {
			return fmt.Errorf("dola: 缺少 %s（设备指纹字段必填，缺失会退化成访客态）", key)
		}
	}

	return nil
}

// DolaModels 返回 dola 平台模型列表（副本，防止调用方改到全局目录）。
func DolaModels() []DolaModel {
	out := make([]DolaModel, 0, len(dolaModelCatalog))
	for _, m := range dolaModelCatalog {
		ratios := make([]string, len(m.Ratios))
		copy(ratios, m.Ratios)
		m.Ratios = ratios
		out = append(out, m)
	}

	return out
}

// DolaModelIDs 返回 dola 对外模型名列表。
func DolaModelIDs() []string {
	out := make([]string, 0, len(dolaModelCatalog))
	for _, m := range dolaModelCatalog {
		out = append(out, m.Model)
	}

	return out
}

// LookupDolaModel 按对外模型名查目录项，兼容直接传上游键。
func LookupDolaModel(model string) (DolaModel, bool) {
	if m, ok := resolveDolaPublicModel(model); ok {
		return m, true
	}

	name := strings.ToLower(strings.TrimSpace(model))
	for _, m := range dolaModelCatalog {
		if m.UpstreamModel == name {
			return m, true
		}
	}

	return DolaModel{}, false
}

// isDolaSupportedModel 判断是否在 dola 目录内（大小写不敏感）。
func isDolaSupportedModel(model string) bool {
	_, ok := resolveDolaPublicModel(model)

	return ok
}

// resolveDolaPublicModel 把对外模型名解析成目录项。
// 找不到时返回零值 + false，调用方必须原样回传模型名，不能静默兜底到别的模型。
func resolveDolaPublicModel(model string) (DolaModel, bool) {
	name := strings.ToLower(strings.TrimSpace(model))
	for _, m := range dolaModelCatalog {
		if m.Model == name {
			return m, true
		}
	}

	return DolaModel{}, false
}

// resolveDolaUpstreamModel 把对外模型名解析成上游键。
// 兼容客户端直接传上游键（seedance_v2.0）的情况。
func resolveDolaUpstreamModel(model string) (string, bool) {
	if m, ok := resolveDolaPublicModel(model); ok {
		return m.UpstreamModel, true
	}

	name := strings.ToLower(strings.TrimSpace(model))
	for _, m := range dolaModelCatalog {
		if m.UpstreamModel == name {
			return m.UpstreamModel, true
		}
	}

	return "", false
}

// dolaModelMaxDuration 返回模型时长上限，模型未知时用 dola 侧的最大值兜底。
func dolaModelMaxDuration(model string) int {
	if m, ok := resolveDolaPublicModel(model); ok {
		return m.MaxDurationSeconds
	}

	return 30
}
