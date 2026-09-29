package admin

import (
	"net/http"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// dolaBridgeSettings 是桥配置响应。
type dolaBridgeSettings struct {
	// URL 是桥地址；空表示使用内置本地签名（常态）。
	URL string `json:"url"`
	// Enabled 为 true 时走桥。桥是应急手段，常态应关闭。
	Enabled bool `json:"enabled"`
	// Note 是一句人话说明，解释什么时候才该开。
	Note string `json:"note"`
}

// dolaBridgeNote 是桥的说明文案，保存与读取共用一份，避免两处说法不一致。
const dolaBridgeNote = "桥是应急手段：仅在本地 goja 签不出合法 a_bogus 时才需要。常态应留空。"

// GetBridge 读取 dola 签名桥配置。
//
// GET /admin/settings/dola-bridge
func (h *DolaHandler) GetBridge(c *gin.Context) {
	if h == nil || h.settings == nil {
		response.Error(c, http.StatusServiceUnavailable, "Settings service not available")
		return
	}

	raw, err := h.settings.GetValue(c.Request.Context(), service.DolaBridgeSettingsKey)
	if err != nil {
		response.Error(c, http.StatusInternalServerError, "Failed to read dola bridge config")
		return
	}

	url := strings.TrimSpace(raw)
	response.Success(c, dolaBridgeSettings{URL: url, Enabled: url != "", Note: dolaBridgeNote})
}

// updateDolaBridgeRequest 是桥配置保存请求。
type updateDolaBridgeRequest struct {
	// URL 为空表示关闭桥，回到本地签名。
	URL string `json:"url"`
}

// UpdateBridge 保存 dola 签名桥配置。
//
// PUT /admin/settings/dola-bridge
func (h *DolaHandler) UpdateBridge(c *gin.Context) {
	if h == nil || h.settings == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")
		return
	}

	var req updateDolaBridgeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}

	url := strings.TrimRight(strings.TrimSpace(req.URL), "/")
	// 必须是 http(s)：桥在本机/内网，其它协议没有意义。
	if url != "" && !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		response.BadRequest(c, "url must start with http:// or https://")
		return
	}

	if err := h.settings.Set(c.Request.Context(), service.DolaBridgeSettingsKey, url); err != nil {
		response.Error(c, http.StatusInternalServerError, "Failed to save dola bridge config")
		return
	}

	// 立刻推给运行中的 client：桥配置改完就生效，不能等 60s 缓存过期。
	h.videos.ApplyBridge(url)

	response.Success(c, dolaBridgeSettings{URL: url, Enabled: url != "", Note: dolaBridgeNote})
}

// dolaBridgeTestResponse 是桥连通性测试结果。
type dolaBridgeTestResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
}

// TestBridge 测试 dola 签名桥连通性。
//
// POST /admin/settings/dola-bridge/test
//
// 只测「能不能连上」，不发起真实生成：测试动作不该消耗上游额度。
func (h *DolaHandler) TestBridge(c *gin.Context) {
	if h == nil || h.settings == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")
		return
	}

	raw, err := h.settings.GetValue(c.Request.Context(), service.DolaBridgeSettingsKey)
	if err != nil {
		response.Error(c, http.StatusInternalServerError, "Failed to read dola bridge config")
		return
	}

	url := strings.TrimRight(strings.TrimSpace(raw), "/")
	if url == "" {
		response.Success(c, dolaBridgeTestResponse{
			OK:      true,
			Message: "未配置桥，当前使用内置本地签名（推荐）。",
		})
		return
	}

	ok, message := h.videos.ProbeBridge(c.Request.Context(), url)
	response.Success(c, dolaBridgeTestResponse{OK: ok, Message: message})
}
