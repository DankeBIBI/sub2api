package admin

import (
	"errors"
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
type importDolaRequest struct {
	// AccountID 非空表示更新已有账号（覆盖 cookie，沿用原设备身份）。
	AccountID int64 `json:"account_id"`
	// Cookie 是浏览器登录态 cookie 串。
	Cookie string `json:"cookie"`
	// Name 是账号显示名；新建时必填。
	Name string `json:"name"`
	// Region 沿用/指定区域码，空则 HK。
	Region string `json:"region"`
	// ProxyURL 账号级代理，空则用平台级。
	ProxyURL string `json:"proxy_url"`
	// GroupIDs 是该账号所属分组；新建时至少要有一个才能被调度。
	GroupIDs []int64 `json:"group_ids"`
}

// importDolaResponse 是导入结果。
type importDolaResponse struct {
	AccountID int64 `json:"account_id"`
	// Created 为 true 表示新建，false 表示覆盖更新。
	Created bool `json:"created"`
	// RiskState 是风控态：clean / risk_controlled / unknown。
	RiskState string `json:"risk_state"`
	// RiskNote 是风控提示（无风险时为空）。
	RiskNote string `json:"risk_note"`
	// DeviceGenerated 标记设备指纹由服务端生成。
	DeviceGenerated bool `json:"device_generated"`
	// ProbeStarted 标记已触发后台登录态探测。
	ProbeStarted bool `json:"probe_started"`
}

// ImportCookie 导入或更新一个 dola 账号。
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

	result, err := h.videos.ImportCookie(c.Request.Context(), service.DolaImportInput{
		AccountID: req.AccountID,
		Cookie:    req.Cookie,
		Region:    req.Region,
		ProxyURL:  req.ProxyURL,
	})
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}

	credentials := service.DolaCredentialsFromImport(result)

	// 新建与更新走不同的 service 方法：更新要保留账号的调度配置、
	// 分组归属等一切非凭据字段。
	accountID := req.AccountID
	created := false
	if accountID > 0 {
		if err := h.updateAccount(c, accountID, credentials); err != nil {
			response.ErrorFrom(c, err)
			return
		}
	} else {
		name := strings.TrimSpace(req.Name)
		if name == "" {
			response.BadRequest(c, "name is required")
			return
		}

		newID, err := h.createAccount(c, name, credentials, req.GroupIDs)
		if err != nil {
			response.ErrorFrom(c, err)
			return
		}
		accountID = newID
		created = true
	}

	// 导入后立即做一次登录态探测（后台异步）。
	// 导入时就能知道 cookie 是不是游客态，比等第一次生成失败再排查快得多。
	h.videos.StartPendingCheck(accountID)

	response.Success(c, importDolaResponse{
		AccountID:       accountID,
		Created:         created,
		RiskState:       string(result.RiskState),
		RiskNote:        result.RiskNote,
		DeviceGenerated: true,
		ProbeStarted:    true,
	})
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
