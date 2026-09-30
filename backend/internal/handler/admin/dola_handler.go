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
// 语义对齐 image2api：多条 cookie = 多个账号。管理员从浏览器复制
// N 个号就粘 N 行进来，服务端逐条独立成号，坏的那条不拖累其他条。
type importDolaRequest struct {
	// AccountID 非空表示更新已有账号（覆盖 cookie，沿用原设备身份）。
	// 批量导入场景下必须为 0。
	AccountID int64 `json:"account_id"`
	// Cookies 是待导入的 cookie 列表；多条 = 多个账号。
	// 至少要有一个非空项。空的项会被跳过。
	Cookies []string `json:"cookies"`
	// Cookie 是单条导入的兼容字段；Cookies 为空时用它。
	Cookie string `json:"cookie"`
	// NamePrefix 是新账号的显示名前缀。留空时按 "Dola-1"、"Dola-2" 自动编号。
	// 只有 Cookies 长度为 1 且显式传了 Name 时才用 Name（见 Name 字段）。
	NamePrefix string `json:"name_prefix"`
	// Name 是单条导入时的账号显示名；新建时必填（批量场景改用 NamePrefix）。
	Name string `json:"name"`
	// Region 沿用/指定区域码，空则 HK。
	Region string `json:"region"`
	// ProxyURL 账号级代理，空则用平台级。
	ProxyURL string `json:"proxy_url"`
	// GroupIDs 是这些账号所属分组；新建时至少要有一个才能被调度。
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

	if len(req.GroupIDs) == 0 && req.AccountID == 0 {
		response.BadRequest(c, "dola: 至少需要选择一个分组（账号需在分组内才能被调度）")
		return
	}

	items := make([]dolaImportItem, 0, len(cookies))
	succeeded := 0
	failed := 0

	// 已占用的显示名，用于去掉 NamePrefix 后的自动编号去重。
	takenNames := h.dolaTakenNames(c)

	for idx, raw := range cookies {
		item := h.importOneCookie(c, req, raw, idx, len(cookies), takenNames)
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

	newID, err := h.createAccount(c, name, credentials, req.GroupIDs)
	if err != nil {
		item.Error = err.Error()

		return item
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
