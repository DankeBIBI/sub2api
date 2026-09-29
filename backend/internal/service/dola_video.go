package service

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
)

// dola 视频任务状态。取值与 OpenAI Videos API 完全对齐，
// 这样客户端（infinite-canvas 等）无需为 dola 单独写一套状态机。
const (
	DolaVideoStatusQueued     = "queued"
	DolaVideoStatusInProgress = "in_progress"
	DolaVideoStatusCompleted  = "completed"
	DolaVideoStatusFailed     = "failed"
)

// dola 业务错误。
var (
	// ErrDolaDailyLimit 表示所有候选账号当日额度均已用尽，可换时段重试。
	ErrDolaDailyLimit = errors.New("dola: 全部账号今日生成额度已用尽")
	// ErrDolaTaskNotFound 表示 task_id 不存在或不属于当前用户。
	ErrDolaTaskNotFound = errors.New("dola: 视频任务不存在")
	// ErrDolaAccountNotReady 表示没有账号同时满足 cookie 与设备指纹要求。
	ErrDolaAccountNotReady = errors.New("dola: 没有可用账号（cookie 或设备指纹不完整）")
	// ErrDolaModelNotSupported 表示模型不在 dola 目录内。
	ErrDolaModelNotSupported = errors.New("dola: 不支持的模型")
)

// dolaSubmitTimeout 是单次提交的上限。
// SSE 端点在返回 conversation_id 后即结束，900s 是给上游慢响应留的余量。
const dolaSubmitTimeout = 900 * time.Second

// DolaVideoStore 是任务持久化 + 每日额度统计的端口。
type DolaVideoStore interface {
	CreateTask(ctx context.Context, input DolaVideoTaskInput) (DolaVideoTaskRecord, error)
	GetTask(ctx context.Context, taskID string) (DolaVideoTaskRecord, error)
	// TaskGroupID 返回任务提交时的分组，nil 表示当时走的是平台级账号池。
	TaskGroupID(ctx context.Context, taskID string) (*int64, error)
	MarkInProgress(ctx context.Context, taskID string, conversationID string) error
	MarkCompleted(ctx context.Context, taskID string, result *dola.VideoResult, remainingQuota int) error
	MarkFailed(ctx context.Context, taskID string, message string) error
	MarkBilled(ctx context.Context, taskID string) error

	// 每日额度统计端口
	DolaDailyUsageCounts(ctx context.Context, accountID int64, day string) (map[string]int, error)
	RecordDolaDailyUsage(ctx context.Context, accountID int64, upstreamModel string, day string) error
}

// DolaVideoAccountPool 是 dola 账号候选池端口。
type DolaVideoAccountPool interface {
	ListDolaAccountsForGroup(ctx context.Context, groupID *int64) ([]Account, error)
}

// DolaVideoTaskInput 是落库所需的全部字段。
type DolaVideoTaskInput struct {
	TaskID          string
	UserID          int64
	APIKeyID        *int64
	AccountID       int64
	GroupID         *int64
	Model           string
	UpstreamModel   string
	Prompt          string
	Ratio           string
	DurationSeconds int
}

// DolaVideoTaskRecord 是从存储读回的任务快照。
type DolaVideoTaskRecord struct {
	TaskID           string
	UserID           int64
	AccountID        int64
	Model            string
	UpstreamModel    string
	Status           string
	ConversationID   string
	VideoURL         string
	Vid              string
	Width            int
	Height           int
	Size             string
	DurationSeconds  int
	OutputDuration   float64
	RemainingQuota   int
	LastErrorMessage string
	Billed           bool
	CreatedAt        time.Time
	CompletedAt      *time.Time
}

// DolaVideoService 承载 dola 视频的提交与轮询。
type DolaVideoService struct {
	store DolaVideoStore
	pool  DolaVideoAccountPool
	// platformProxy 是平台级代理（未单独给账号配代理时用），惰性解析。
	// dola 需海外出口，平台级配置能避免每个账号重复填。
	platformProxy string
	// resolveProxy 惰性读取平台代理，由 wire 注入（依赖 settings 表）。
	resolveProxy func(ctx context.Context) string
	// newClient 抽成字段是为了按代理切换 client，同时给测试留注入点。
	newClient func() *dola.Client
}

// newDolaClient 默认无桥、无代理的 client（代理在 clientForAccount 里按账号覆盖）。
func newDolaClient() *dola.Client {
	return dola.NewClient("", "")
}

// NewDolaVideoService 构造 dola 视频服务。
//
// platformProxy 来自 dola 平台全局配置，账号级 proxy_url 优先级更高。
func NewDolaVideoService(store DolaVideoStore, pool DolaVideoAccountPool, platformProxy string) *DolaVideoService {
	return &DolaVideoService{
		store:         store,
		pool:          pool,
		platformProxy: platformProxy,
		newClient:     newDolaClient,
	}
}

// newDolaTaskID 生成对外暴露的 job id。
// 形如 dola_<26 位 base32>：带平台前缀便于日志与客户端排错，
// 随机部分保证不可枚举（否则可被遍历拉取他人任务）。
func newDolaTaskID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// crypto/rand 失败属于系统级异常；此时退化为时间戳拼接，
		// 保证仍然唯一（宁可不可枚举性下降，也不要让整个提交链路挂掉）。
		return "dola_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	}

	return "dola_" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(buf[:]))
}

// SubmitInput 是一次提交请求的入参。
type SubmitInput struct {
	UserID   int64
	APIKeyID *int64
	// GroupID 决定账号池范围。nil 表示不限分组（平台级账号池）。
	GroupID         *int64
	Model           string
	Prompt          string
	Ratio           string
	DurationSeconds int
}

// Submit 提交一个 dola 视频生成任务。
//
// 流程：解析模型 → 选账号（剔除 cookie/设备不合格与当日额度用尽的）→
// 落库 queued → 提交上游拿 conversation_id → 记 in_progress → 占用额度。
// 任一候选账号提交失败会顺延到下一个；全部失败才把任务标 failed。
func (s *DolaVideoService) Submit(ctx context.Context, in SubmitInput) (DolaVideoTaskRecord, error) {
	upstreamModel, ok := resolveDolaUpstreamModel(in.Model)
	if !ok {
		return DolaVideoTaskRecord{}, fmt.Errorf("%w: %q", ErrDolaModelNotSupported, in.Model)
	}

	ratio := normalizeDolaRatio(in.Ratio)
	duration := normalizeDolaDuration(in.DurationSeconds, in.Model)

	// -- 账号筛选 --
	candidates, err := s.pool.ListDolaAccountsForGroup(ctx, in.GroupID)
	if err != nil {
		return DolaVideoTaskRecord{}, fmt.Errorf("dola: 拉取账号池失败: %w", err)
	}

	ready := dolaAccountCandidates(candidates)
	available := filterDolaDailyQuota(ctx, s.store, ready, upstreamModel, time.Now())
	if len(available) == 0 {
		// 区分「全是坏号」与「都是额度用尽」：这两种要给用户完全不同的提示。
		if len(ready) == 0 {
			return DolaVideoTaskRecord{}, ErrDolaAccountNotReady
		}

		return DolaVideoTaskRecord{}, ErrDolaDailyLimit
	}

	// -- 落库 --
	taskID := newDolaTaskID()
	record, err := s.store.CreateTask(ctx, DolaVideoTaskInput{
		TaskID:          taskID,
		UserID:          in.UserID,
		APIKeyID:        in.APIKeyID,
		AccountID:       available[0].ID,
		GroupID:         in.GroupID,
		Model:           in.Model,
		UpstreamModel:   upstreamModel,
		Prompt:          in.Prompt,
		Ratio:           ratio,
		DurationSeconds: duration,
	})
	if err != nil {
		return DolaVideoTaskRecord{}, fmt.Errorf("dola: 创建任务失败: %w", err)
	}

	convID, remaining, err := s.submitWithFailover(ctx, available, in, upstreamModel, duration, ratio)
	if err != nil {
		_ = s.store.MarkFailed(ctx, taskID, err.Error())

		return record, err
	}

	if err := s.store.MarkInProgress(ctx, taskID, convID); err != nil {
		_ = s.store.MarkFailed(ctx, taskID, err.Error())

		return record, err
	}

	// 占用额度放在 MarkInProgress 之后：只有真正建了会话才算消耗。
	// 放在前面会在提交失败时白白吃掉一次免费机会。
	if recErr := s.store.RecordDolaDailyUsage(ctx, available[0].ID, upstreamModel, dolaUsageDay(time.Now())); recErr != nil {
		slog.Warn("dola: 记录每日额度失败", "task_id", taskID, "err", recErr)
	}

	record.ConversationID = convID
	record.Status = DolaVideoStatusInProgress
	record.RemainingQuota = remaining

	return record, nil
}

// submitWithFailover 依次尝试候选账号，返回第一个成功的会话 id。
func (s *DolaVideoService) submitWithFailover(
	ctx context.Context,
	candidates []Account,
	in SubmitInput,
	upstreamModel string,
	duration int,
	ratio string,
) (string, int, error) {
	var lastErr error

	for i := range candidates {
		acc := &candidates[i]

		device, deviceOK := acc.DolaDevice()
		if !deviceOK {
			lastErr = fmt.Errorf("%w: account=%d 设备指纹缺失", ErrDolaAccountNotReady, acc.ID)
			continue
		}

		req := dola.VideoRequest{
			Cookie:          acc.GetDolaCookie(),
			Device:          device,
			Prompt:          in.Prompt,
			Model:           upstreamModel,
			Ratio:           ratio,
			DurationSeconds: duration,
		}

		submitCtx, cancel := context.WithTimeout(ctx, dolaSubmitTimeout)
		convID, remaining, err := s.clientForAccount(ctx, acc).SubmitVideo(submitCtx, req)
		cancel()
		if err == nil {
			return convID, remaining, nil
		}

		lastErr = err
		slog.Warn("dola: 账号提交失败，尝试下一个",
			"account_id", acc.ID, "has_proxy", acc.GetDolaProxyURL() != "", "err", err)
	}

	if lastErr == nil {
		lastErr = ErrDolaAccountNotReady
	}

	return "", -1, lastErr
}

// clientForAccount 按账号代理配置生成 client。
//
// 每个账号必须走自己的代理：dola 是海外站点，代理缺失/错误的表现就是超时，
// 而账号 cookie 与出口 IP 是绑定的，换出口同样会触发风控。
func (s *DolaVideoService) clientForAccount(ctx context.Context, acc *Account) *dola.Client {
	proxy := acc.GetDolaProxyURL()
	if proxy == "" {
		proxy = s.resolvePlatformProxy(ctx)
	}

	if proxy == "" {
		return s.newClient()
	}

	client := s.newClient()
	client.SetProxy(proxy)

	return client
}

// resolvePlatformProxy 取平台级代理。
func (s *DolaVideoService) resolvePlatformProxy(ctx context.Context) string {
	if s.resolveProxy != nil {
		return strings.TrimSpace(s.resolveProxy(ctx))
	}

	return strings.TrimSpace(s.platformProxy)
}

// dolaAccountCandidates 过滤出可用的 dola 账号：状态激活 + cookie 合格 + 设备指纹完整。
//
// 这里不查额度（每账号一次查询，较贵），额度筛选由 filterDolaDailyQuota 统一做。
func dolaAccountCandidates(candidates []Account) []Account {
	ready := make([]Account, 0, len(candidates))
	for i := range candidates {
		if dolaAccountReady(&candidates[i]) {
			ready = append(ready, candidates[i])
		}
	}

	return ready
}

// dolaAccountReady 判断单个账号能否用于 dola 提交。
func dolaAccountReady(acc *Account) bool {
	if acc == nil || !acc.IsActive() {
		return false
	}

	if !acc.DolaCookieReady() {
		return false
	}

	_, deviceOK := acc.DolaDevice()

	return deviceOK
}

// normalizeDolaRatio 归一画幅，非法/缺省一律回落 16:9。
// 上游对画幅敏感且没有可读的错误文案，故静默兜底而不是透传非法值。
func normalizeDolaRatio(ratio string) string {
	switch ratio {
	case "16:9", "9:16", "1:1":
		return ratio
	default:
		return "16:9"
	}
}

// normalizeDolaDuration 归一时长：缺省 5s，上限按模型目录裁剪。
func normalizeDolaDuration(duration int, model string) int {
	if duration <= 0 {
		duration = 5
	}

	if max := dolaModelMaxDuration(model); duration > max {
		return max
	}

	return duration
}

// GetTask 读取任务、校验归属，并在未完成时顺带推进一次轮询。
func (s *DolaVideoService) GetTask(ctx context.Context, taskID string, userID int64) (DolaVideoTaskRecord, error) {
	record, err := s.store.GetTask(ctx, taskID)
	if err != nil {
		return DolaVideoTaskRecord{}, err
	}

	// 归属校验在 service 层做，避免 handler 漏判导致越权读别人的任务。
	if record.UserID != userID {
		return DolaVideoTaskRecord{}, ErrDolaTaskNotFound
	}

	if record.Status != DolaVideoStatusInProgress && record.Status != DolaVideoStatusQueued {
		return record, nil
	}

	updated, pollErr := s.pollTask(ctx, &record)
	if pollErr != nil {
		if !dola.IsTerminalPollError(pollErr) {
			// 偶发错误不终结任务：保持 in_progress，让客户端下次再来试。
			return record, nil
		}

		if failErr := s.store.MarkFailed(ctx, taskID, pollErr.Error()); failErr != nil {
			slog.Warn("dola: 标记任务失败出错", "task_id", taskID, "err", failErr)
		}

		record.Status = DolaVideoStatusFailed
		record.LastErrorMessage = pollErr.Error()

		return record, nil
	}

	if updated != nil {
		return *updated, nil
	}

	return record, nil
}

// pollTask 对未完成任务做一次轮询。
//
// 返回 (nil, nil) 表示还在生成中；返回 (*record, nil) 表示已出片；
// 返回 (nil, err) 表示出错，调用方用 dola.IsTerminalPollError 判定是否终结。
func (s *DolaVideoService) pollTask(ctx context.Context, record *DolaVideoTaskRecord) (*DolaVideoTaskRecord, error) {
	if record.AccountID == 0 {
		return nil, fmt.Errorf("%w: 任务未记录账号", ErrDolaTaskNotFound)
	}

	acc, err := s.findDolaAccountByID(ctx, record.TaskID, record.AccountID)
	if err != nil {
		return nil, err
	}

	device, ok := acc.DolaDevice()
	if !ok {
		return nil, fmt.Errorf("%w: account=%d 设备指纹缺失", ErrDolaAccountNotReady, acc.ID)
	}

	result, err := s.clientForAccount(ctx, &acc).PollVideoOnce(ctx, acc.GetDolaCookie(), device, record.ConversationID)
	if err != nil {
		return nil, err
	}

	if result == nil {
		// 仍在出片，状态保持 in_progress。
		return nil, nil
	}

	remaining := record.RemainingQuota
	if result.ImageTokens >= 0 {
		remaining = result.ImageTokens
	}

	if err := s.store.MarkCompleted(ctx, record.TaskID, result, remaining); err != nil {
		return nil, err
	}

	record.Status = DolaVideoStatusCompleted
	record.VideoURL = result.VideoURL
	record.Vid = result.VID
	record.Width = result.Width
	record.Height = result.Height
	record.Size = dolaVideoSizeTag(result.Width, result.Height)
	record.RemainingQuota = remaining
	record.CompletedAt = dolaTimePtr(time.Now())

	return record, nil
}

// findDolaAccountByID 找回提交时的那个账号。
//
// 必须拿回**同一个**账号：换号会拿不到原会话的产物。
// 任务可能被提交到「分组池」或「平台池」任一范围，因此两处都要找。
func (s *DolaVideoService) findDolaAccountByID(ctx context.Context, taskID string, accountID int64) (Account, error) {
	scopes := []*int64{nil}

	groupID, err := s.store.TaskGroupID(ctx, taskID)
	if err == nil && groupID != nil {
		scopes = append(scopes, groupID)
	}

	for _, scope := range scopes {
		candidates, listErr := s.pool.ListDolaAccountsForGroup(ctx, scope)
		if listErr != nil {
			continue
		}

		for i := range candidates {
			if candidates[i].ID == accountID {
				return candidates[i], nil
			}
		}
	}

	return Account{}, fmt.Errorf("%w: account=%d 已从池中移除", ErrDolaAccountNotReady, accountID)
}

// OpenVideoStream 返回任务产物的可下载地址。
//
// dola 产物是带签名的直链（不校验 cookie），handler 直接 302 跳上游，
// 由客户端自行下载，避免在 sub2api 侧中转大文件。
func (s *DolaVideoService) OpenVideoStream(ctx context.Context, taskID string, userID int64) (string, error) {
	record, err := s.GetTask(ctx, taskID, userID)
	if err != nil {
		return "", err
	}

	if record.Status != DolaVideoStatusCompleted {
		return "", fmt.Errorf("dola: 任务尚未完成（当前 %s）", record.Status)
	}

	if record.VideoURL == "" {
		return "", fmt.Errorf("%w: 任务没有产物地址", ErrDolaTaskNotFound)
	}

	return record.VideoURL, nil
}

// MarkBilled 标记任务已结算，防止客户端重复观测 content 时二次计费。
func (s *DolaVideoService) MarkBilled(ctx context.Context, taskID string) error {
	return s.store.MarkBilled(ctx, taskID)
}

// dolaVideoSizeTag 把宽高归一成 "WxH" 标签。
// 宽或高为 0 时返回空串：宁可不展示，也不要给客户端一个假的 "0x0"。
func dolaVideoSizeTag(width, height int) string {
	if width <= 0 || height <= 0 {
		return ""
	}

	return fmt.Sprintf("%dx%d", width, height)
}

// dolaTimePtr 返回时间指针（ent 的可选时间字段是 *time.Time）。
func dolaTimePtr(t time.Time) *time.Time {
	return &t
}
