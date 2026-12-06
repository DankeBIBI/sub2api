package admin

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// DolaHandler 提供 dola 账号的导入与检测能力。
//
// 形态对齐 image2api：管理员只贴浏览器 cookie，设备指纹由服务端生成。
// 让管理员去浏览器抓四个 19 位数字既不现实也容易出错。
type DolaHandler struct {
	videos *service.DolaVideoService
	// accounts 负责创建/更新账号实体。
	accounts *service.AccountService
	// settings 负责读写桥配置。
	settings service.SettingRepository
}

// NewDolaHandler 构造 dola 管理 handler。
func NewDolaHandler(
	videos *service.DolaVideoService,
	accounts *service.AccountService,
	settings service.SettingRepository,
) *DolaHandler {
	return &DolaHandler{videos: videos, accounts: accounts, settings: settings}
}

// importDolaRequest 是 cookie 导入请求。
//
// 与 image2api 的 ImportDolaCookie 保持一致：**管理员只需要提供 cookie**。
// 名字、区域、代理、分组、设备指纹全部由服务端决定，不让管理员填：
//   - 名字   → 自动 "Dola-N" 编号并去重
//   - 区域   → 默认 HK
//   - 代理   → 留空则用平台级代理
//   - 分组   → 留空则自动选用已有 dola/composite 分组，没有则自动建一个
//   - 设备   → 服务端生成（更新时沿用原设备身份）
//
// 多条 cookie = 多个账号：管理员从浏览器复制 N 个号就粘 N 行进来，
// 服务端逐条独立成号，坏的那条不拖累其他条。
type importDolaRequest struct {
	// AccountID 非空表示更新已有账号（覆盖 cookie，沿用原设备身份）。
	// 批量导入场景下必须为 0。
	AccountID int64 `json:"account_id"`
	// Cookies 是待导入的 cookie 列表；多条 = 多个账号。
	// 空的项会被跳过。Cookies 为空时回退到 Cookie 字段。
	Cookies []string `json:"cookies"`
	// Cookie 是单条导入的兼容字段，也是 image2api 的原始字段名。
	Cookie string `json:"cookie"`
	// NamePrefix 是新账号的显示名前缀；留空则用 "Dola"。
	NamePrefix string `json:"name_prefix"`
	// Name 是单条导入时的账号显示名；留空则自动编号。
	Name string `json:"name"`
	// Region 沿用/指定区域码；留空则 HK。
	Region string `json:"region"`
	// ProxyURL 账号级代理；留空则用平台级代理。
	ProxyURL string `json:"proxy_url"`
	// GroupIDs 是这些账号所属分组；留空则服务端自动解析。
	GroupIDs []int64 `json:"group_ids"`
}

// dolaImportItem 是单条 cookie 的导入明细。
type dolaImportItem struct {
	// Index 是该条在请求里的序号（从 0 开始），前端用它回显对应行。
	Index int `json:"index"`
	// Name 是最终落库的账号显示名。
	Name string `json:"name"`
	// AccountID 是账号 id；本条失败时为 0。
	AccountID int64 `json:"account_id"`
	// Created 为 true 表示新建，false 表示覆盖更新。
	Created bool `json:"created"`
	// Success 标记本条是否成功。
	Success bool `json:"success"`
	// RiskState 是风控态：clean / risk_controlled / unknown。
	RiskState string `json:"risk_state"`
	// RiskNote 是风控提示（无风险时为空）。
	RiskNote string `json:"risk_note"`
	// Error 是本条失败原因（成功时为空）。
	Error string `json:"error"`
	// Preview 是 cookie 的脱敏预览，便于管理员核对行与号的对应关系。
	Preview string `json:"preview"`
}

// importDolaResponse 是导入结果。
type importDolaResponse struct {
	// Total 是有效 cookie 条数。
	Total int `json:"total"`
	// Succeeded / Failed 是逐条结果。
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	// Items 是逐条明细，顺序与请求一致。
	Items []dolaImportItem `json:"items"`
	// DeviceGenerated 标记设备指纹由服务端生成。
	DeviceGenerated bool `json:"device_generated"`
	// ProbeStarted 标记已触发后台登录态探测。
	ProbeStarted bool `json:"probe_started"`
	// GroupIDs 是本次实际绑定的分组；请求未指定时为服务端自动解析结果。
	GroupIDs []int64 `json:"group_ids"`
	// GroupName 是自动选中的分组名（仅当服务端自动解析时回填）。
	GroupName string `json:"group_name"`
}

// ImportCookie 导入一个或多个 dola 账号。
//
// POST /admin/accounts/dola/import-cookie
func (h *DolaHandler) ImportCookie(c *gin.Context) {
	if h == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")
		return
	}

	var req importDolaRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}

	if req.AccountID > 0 {
		if len(dolaImportCookies(req)) > 1 {
			response.BadRequest(c, "update mode only accepts a single cookie")
			return
		}
	}

	cookies := dolaImportCookies(req)

	if len(cookies) == 0 {
		response.BadRequest(c, "dola: 至少需要一条 cookie")
		return
	}

	// 新建时分组不能为空（账号必须在分组内才会被调度），但管理员不必选：
	// 服务端自动挑一个 dola / composite 分组，没有就建一个。
	groupIDs := req.GroupIDs
	groupName := ""
	if len(groupIDs) == 0 && req.AccountID == 0 {
		resolved, name, err := h.resolveDolaGroup(c)
		if err != nil {
			response.Error(c, http.StatusInternalServerError, err.Error())
			return
		}
		groupIDs = resolved
		groupName = name
	}

	items := make([]dolaImportItem, 0, len(cookies))
	succeeded := 0
	failed := 0

	// 已占用的显示名，用于去掉 NamePrefix 后的自动编号去重。
	takenNames := h.dolaTakenNames(c)

	for idx, raw := range cookies {
		item := h.importOneCookie(c, req, raw, idx, len(cookies), groupIDs, takenNames)
		if item.Success {
			succeeded++
		} else {
			failed++
		}

		items = append(items, item)
	}

	response.Success(c, importDolaResponse{
		Total:           len(cookies),
		Succeeded:       succeeded,
		Failed:          failed,
		Items:           items,
		DeviceGenerated: true,
		ProbeStarted:    true,
		GroupIDs:        groupIDs,
		GroupName:       groupName,
	})
}

// dolaImportCookies 取出待导入的 cookie 列表，兼容旧的单条字段。
func dolaImportCookies(req importDolaRequest) []string {
	raws := req.Cookies
	if len(raws) == 0 && strings.TrimSpace(req.Cookie) != "" {
		raws = []string{req.Cookie}
	}

	out := make([]string, 0, len(raws))
	for _, raw := range raws {
		if strings.TrimSpace(raw) == "" {
			continue
		}

		out = append(out, raw)
	}

	return out
}

// importOneCookie 逐条导入一个 cookie。
//
// 每条独立：一条失败（不是 dola cookie / 名字冲突 / 建号失败）只标记本条
// error，不中断整批 —— image2api 的批量导入同样是逐条串行、成功失败分列。
func (h *DolaHandler) importOneCookie(
	c *gin.Context,
	req importDolaRequest,
	raw string,
	idx int,
	total int,
	groupIDs []int64,
	takenNames map[string]bool,
) dolaImportItem {
	item := dolaImportItem{Index: idx, Preview: dolaCookiePreview(raw)}

	result, err := h.videos.ImportCookie(c.Request.Context(), service.DolaImportInput{
		AccountID: req.AccountID,
		Cookie:    raw,
		Region:    req.Region,
		ProxyURL:  req.ProxyURL,
	})
	if err != nil {
		item.Error = err.Error()

		return item
	}

	credentials := service.DolaCredentialsFromImport(result)

	// 新建与更新走不同的 service 方法：更新要保留账号的调度配置、
	// 分组归属等一切非凭据字段。
	if req.AccountID > 0 {
		if err := h.updateAccount(c, req.AccountID, credentials); err != nil {
			item.Error = err.Error()

			return item
		}

		h.videos.StartPendingCheck(req.AccountID)
		item.AccountID = req.AccountID
		item.Success = true

		return item
	}

	name := dolaImportName(req, idx, total, takenNames)
	item.Name = name

	newID, err := h.createAccount(c, name, credentials, groupIDs)
	if err != nil {
		item.Error = err.Error()

		return item
	}

	// 打开调度开关：账号池走 ListSchedulableByGroupIDAndPlatform，
	// schedulable=false 的账号根本进不了候选池，导入成功也永远出不了片。
	// 这是 sub2api 特有的手动开关，image2api 没有这层 —— 导入即可用。
	//
	// 打不开不判本条失败：账号已建好，管理员可在列表里手动打开。
	if svc, svcErr := h.accountService(); svcErr == nil {
		if schedErr := svc.SetSchedulable(c.Request.Context(), newID, true); schedErr != nil {
			slog.Warn("dola: 打开调度开关失败", "account_id", newID, "err", schedErr)
		}
	}

	// 导入后立即做一次登录态探测（后台异步）。
	// 导入时就能知道 cookie 是不是游客态，比等第一次生成失败再排查快得多。
	h.videos.StartPendingCheck(newID)
	item.AccountID = newID
	item.Created = true
	item.Success = true
	item.RiskState = string(result.RiskState)
	item.RiskNote = result.RiskNote

	return item
}

// dolaImportName 生成新账号的显示名。
//
// 顺序：显式 Name（仅单条）→ 前缀 + 自动编号 → "Dola-N" 兜底。
// 去重范围是本次导入内已用名（takenNames，会被就地写入）+ 调用方预置的
// 已有账号名。纯函数：不碰 gin / 仓储，便于单测。
func dolaImportName(
	req importDolaRequest,
	idx int,
	total int,
	takenNames map[string]bool,
) string {
	explicit := strings.TrimSpace(req.Name)
	if total == 1 && explicit != "" {
		return explicit
	}

	prefix := strings.TrimSpace(req.NamePrefix)
	if prefix == "" {
		prefix = dolaDefaultNamePrefix
	}

	// 显式 Name 在批量场景下当「前缀」用：显式给了就当前缀，
	// 保证 admin 能用同一个名字模板批量建号。
	if total > 1 && explicit != "" {
		prefix = explicit
	}

	for suffix := 1; ; suffix++ {
		candidate := fmt.Sprintf("%s-%d", prefix, idx+suffix)
		if !takenNames[candidate] {
			takenNames[candidate] = true

			return candidate
		}
	}
}

// dolaDefaultNamePrefix 是未指定前缀时的默认账号名前缀。
const dolaDefaultNamePrefix = "Dola"

// resolveDolaGroup 解析 dola 账号该绑到哪个分组。
//
// 管理员只提供 cookie（与 image2api 一致），分组由服务端决定：
//  1. 跟随已有 dola 账号所在的分组 —— 同一批号进同一组，最可预期
//  2. 都没有则自动建/复用一个 composite 分组
//
// 为什么允许自动建组：账号必须在分组内才会被调度，但 dola 导入没有
// 选分组的入口。首次导入时若系统里一个 dola 账号都没有，让管理员先
// 去分组管理手工建一个才回来导入，这个流程没人走得通。
// 建的分组定价字段全为零值，管理员可随时在分组管理里调整。
func (h *DolaHandler) resolveDolaGroup(c *gin.Context) ([]int64, string, error) {
	svc, err := h.accountService()
	if err != nil {
		return nil, "", err
	}

	accounts, err := svc.ListByPlatform(c.Request.Context(), service.PlatformDola)
	if err != nil {
		return nil, "", fmt.Errorf("dola: 读取 dola 账号失败: %w", err)
	}

	for idx := range accounts {
		if len(accounts[idx].GroupIDs) > 0 {
			return []int64{accounts[idx].GroupIDs[0]}, "沿用已有 Dola 账号所在分组", nil
		}
	}

	group, err := svc.EnsureDolaGroup(c.Request.Context(), dolaAutoGroupName)
	if err != nil {
		return nil, "", fmt.Errorf("dola: 准备分组失败: %w", err)
	}

	return []int64{group.ID}, "已自动创建分组「" + group.Name + "」用于承载 Dola 账号", nil
}

// dolaAutoGroupName 是自动创建的 dola 承载分组名。
const dolaAutoGroupName = "Dola"

// dolaTakenNames 收集已占用的 dola 账号显示名。
//
// 目的：批量导入时自动生成的名字不要撞上库里已有的账号。
func (h *DolaHandler) dolaTakenNames(c *gin.Context) map[string]bool {
	taken := make(map[string]bool)

	svc, err := h.accountService()
	if err != nil {
		return taken
	}

	// dola 平台账号量级小，一次全量取回足够覆盖去重需求。
	accounts, err := svc.ListByPlatform(c.Request.Context(), service.PlatformDola)
	if err != nil {
		slog.Warn("dola: 读取现有账号名失败，自动命名可能撞名", "err", err)

		return taken
	}

	for idx := range accounts {
		taken[strings.TrimSpace(accounts[idx].Name)] = true
	}

	return taken
}

// dolaCookiePreview 生成 cookie 的脱敏预览（首字段名 + 尾若干字符）。
func dolaCookiePreview(cookie string) string {
	value := strings.TrimSpace(cookie)
	if value == "" {
		return ""
	}

	first := value
	if idx := strings.Index(value, ";"); idx > 0 {
		first = value[:idx]
	}

	name, _, found := strings.Cut(first, "=")
	if !found {
		return "…"
	}

	return fmt.Sprintf("%s…%s", strings.TrimSpace(name), previewTail(value))
}

// previewTail 取 cookie 串尾部若干字符用于辨识。
func previewTail(cookie string) string {
	const tail = 8

	runes := []rune(cookie)
	if len(runes) <= tail {
		return string(runes)
	}

	return string(runes[len(runes)-tail:])
}

// dolaCheckResponse 是账号检测结果。
type dolaCheckResponse struct {
	LoggedIn       bool   `json:"logged_in"`
	Usable         bool   `json:"usable"`
	RemainingQuota int    `json:"remaining_quota"`
	RiskState      string `json:"risk_state"`
	RiskNote       string `json:"risk_note"`
	Note           string `json:"note"`
}

// CheckAccount 对一个 dola 账号做登录态探测。
//
// POST /admin/accounts/{id}/dola/check
//
// 同步返回：管理员点「检测」就是想立刻看到结果。
// 这里不触发后台异步探测 —— 同步结果已经拿到了，再异步一次是重复请求上游。
func (h *DolaHandler) CheckAccount(c *gin.Context) {
	if h == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")
		return
	}

	accountID, ok := dolaAccountIDFromPath(c)
	if !ok {
		return
	}

	result, err := h.videos.CheckAccount(c.Request.Context(), accountID)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, dolaCheckResponse{
		LoggedIn:       result.LoggedIn,
		Usable:         result.Usable(),
		RemainingQuota: result.RemainingQuota,
		RiskState:      string(result.RiskState),
		RiskNote:       result.RiskNote,
		Note:           result.Note,
	})
}

// dolaTaskIDFromPath 从路由参数解析视频任务 id。
func dolaTaskIDFromPath(c *gin.Context) (string, bool) {
	raw := strings.TrimSpace(c.Param("task_id"))
	if raw == "" {
		response.BadRequest(c, "task id is required")
		return "", false
	}

	return raw, true
}

// ReverseTaskResponse 是冲正（退款）结果。
type ReverseTaskResponse struct {
	// TaskID 是被冲正的任务。
	TaskID string `json:"task_id"`
	// UserID 是被退款的用户。
	UserID int64 `json:"user_id"`
	// RefundedAmount 是实际退回的金额（已含分组倍率，即当初实扣额）。
	RefundedAmount float64 `json:"refunded_amount"`
	// NewBalance 是退款后的用户余额。
	NewBalance float64 `json:"new_balance"`
	// CompensationLogID 是负成本补偿用量行的 id，可在后台用量列表里核对该行。
	CompensationLogID int64 `json:"compensation_log_id"`
	// AlreadyReversed 为 true 表示本次调用没有动钱（此前已冲正过）。
	AlreadyReversed bool `json:"already_reversed"`
}

// ReverseTask 冲正一个已计费的 dola 视频任务（全额退款）。
//
// POST /admin/dola/videos/{task_id}/reverse
//
// 只支持全额冲正，且只能对 completed 且已计费的任务操作；
// 重复调用是幂等的（由数据库 CAS 保证），第二次起 AlreadyReversed=true。
//
// 资金操作，错误分类必须精确：
//   - 任务不存在 → 404（管理员可能输错了 id）
//   - 状态不满足/未计费/找不到原计费行 → 409（不是「重试就能好」的错误，
//     退 400 会诱导客户端改参数重试，退 500 会污染错误告警）
//   - 其余 → 500
func (h *DolaHandler) ReverseTask(c *gin.Context) {
	if h == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")
		return
	}

	taskID, ok := dolaTaskIDFromPath(c)
	if !ok {
		return
	}

	outcome, err := h.videos.DolaReverseTask(c.Request.Context(), taskID)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrDolaTaskNotFound):
			response.NotFound(c, "dola video task not found")
		case errors.Is(err, service.ErrDolaNotReversible),
			errors.Is(err, service.ErrDolaUsageLogNotFound):
			// 409：条件不满足，重试无用。
			response.Error(c, http.StatusConflict, err.Error())
		default:
			response.Error(c, http.StatusInternalServerError, err.Error())
		}

		return
	}

	response.Success(c, ReverseTaskResponse{
		TaskID:            outcome.TaskID,
		UserID:            outcome.UserID,
		RefundedAmount:    outcome.RefundedAmount,
		NewBalance:        outcome.NewBalance,
		CompensationLogID: outcome.CompensationLogID,
		AlreadyReversed:   outcome.AlreadyReversed,
	})
}

// dolaAccountIDFromPath 从路由参数解析账号 id。
func dolaAccountIDFromPath(c *gin.Context) (int64, bool) {
	raw := strings.TrimSpace(c.Param("id"))
	if raw == "" {
		response.BadRequest(c, "account id is required")
		return 0, false
	}

	parsed, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || parsed <= 0 {
		response.BadRequest(c, "invalid account id")
		return 0, false
	}

	return parsed, true
}

// createAccount 新建 dola 账号。
func (h *DolaHandler) createAccount(
	c *gin.Context,
	name string,
	credentials map[string]any,
	groupIDs []int64,
) (int64, error) {
	svc, err := h.accountService()
	if err != nil {
		return 0, err
	}

	created, err := svc.Create(c.Request.Context(), service.CreateAccountRequest{
		Name:        name,
		Platform:    service.PlatformDola,
		Type:        service.AccountTypeAPIKey,
		Credentials: credentials,
		Extra:       map[string]any{},
		GroupIDs:    groupIDs,
	})
	if err != nil {
		return 0, err
	}

	return created.ID, nil
}

// updateAccount 更新已有 dola 账号的凭据。
//
// 只覆盖 credentials，不动 status / 分组 / 备注：
// 管理员粘个新 cookie 换登录态，不该意外把账号停用或移出分组。
func (h *DolaHandler) updateAccount(c *gin.Context, accountID int64, credentials map[string]any) error {
	svc, err := h.accountService()
	if err != nil {
		return err
	}

	existing, err := svc.GetByID(c.Request.Context(), accountID)
	if err != nil {
		return err
	}

	// 保留原凭据里的非 dola 字段（模型映射、池模式等）。
	merged := make(map[string]any)
	for key, value := range existing.Credentials {
		merged[key] = value
	}
	for key, value := range credentials {
		merged[key] = value
	}

	mergedPtr := merged
	_, err = svc.Update(c.Request.Context(), accountID, service.UpdateAccountRequest{
		Credentials: &mergedPtr,
	})

	return err
}

// accountService 取账号服务。
func (h *DolaHandler) accountService() (*service.AccountService, error) {
	if h.accounts == nil {
		return nil, errDolaAccountServiceMissing
	}

	return h.accounts, nil
}

// errDolaAccountServiceMissing 表示账号服务未装配。
var errDolaAccountServiceMissing = errors.New("account service not available")
