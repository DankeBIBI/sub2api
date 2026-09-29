package admin

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// ModelTiersHandler 提供模型档位的后台读写接口。
//
// 独立于 SettingsHandler 而不是塞进通用 settings 的 key-value 接口：
// 档位是**结构化**配置，用通用 KV 存的话，管理员改错一个字符
// 就会让整个目录解析失败，而结构化接口可以校验 + 归一后再落库。
type ModelTiersHandler struct {
	tiers *service.ModelTiersService
}

// NewModelTiersHandler 构造模型档位 handler。
func NewModelTiersHandler(tiers *service.ModelTiersService) *ModelTiersHandler {
	return &ModelTiersHandler{tiers: tiers}
}

// modelTiersResponse 是档位接口的返回体。
type modelTiersResponse struct {
	/** 当前生效的完整目录（内置 + 覆盖） */
	Catalog service.ModelTiersCatalog `json:"catalog"`
	/** 内置默认值，单独返回以便前端标注「哪些是系统默认、哪些被改过」 */
	Builtins service.ModelTiersCatalog `json:"builtins"`
}

// GetModelTiers 返回当前生效的模型档位。
func (h *ModelTiersHandler) GetModelTiers(c *gin.Context) {
	if h == nil || h.tiers == nil {
		response.Error(c, http.StatusServiceUnavailable, "Model tiers service not available")
		return
	}

	response.Success(c, modelTiersResponse{
		Catalog:  h.tiers.GetCatalog(c.Request.Context()),
		Builtins: service.BuiltinModelTiers(),
	})
}

// updateModelTiersRequest 是档位保存请求。
type updateModelTiersRequest struct {
	/** 覆盖目录：只提交需要改的模型即可，未出现的沿用内置值 */
	Catalog service.ModelTiersCatalog `json:"catalog"`
}

// UpdateModelTiers 保存模型档位。
func (h *ModelTiersHandler) UpdateModelTiers(c *gin.Context) {
	if h == nil || h.tiers == nil {
		response.Error(c, http.StatusServiceUnavailable, "Model tiers service not available")
		return
	}

	var req updateModelTiersRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request body")
		return
	}

	// 提交空目录等价于「清空所有自定义、回到内置默认」，
	// 这正是管理页面上「恢复默认」按钮的语义。
	if err := h.tiers.SetCatalog(c.Request.Context(), req.Catalog); err != nil {
		response.Error(c, http.StatusInternalServerError, "Failed to save model tiers")
		return
	}

	response.Success(c, modelTiersResponse{
		Catalog:  h.tiers.GetCatalog(c.Request.Context()),
		Builtins: service.BuiltinModelTiers(),
	})
}
