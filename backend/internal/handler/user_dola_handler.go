package handler

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// UserDolaHandler 提供**登录用户**侧的 dola 额度查询。
//
// 为什么单独一个 handler 而不是塞进 UserHandler：
// UserHandler 的依赖（auth / email / affiliate / quota repo）与 dola 视频
// 服务毫无关系，硬挂上去会让它的构造函数多一个参数并让「dola 服务不可用」
// 这种局部故障影响到整个用户模块的装配。
//
// 与 DolaVideoHandler.DolaVideoCapacity 的区别只有认证方式：
// 那个端点挂在网关组、用 API Key 认证（canvas / infinite-canvas 这类
// 用 Key 调网关的客户端需要它）；这个用会话 JWT（面板 / 小程序）。
// 额度计算逻辑完全共用 DolaVideoService.DolaCapacity，因此两边数字必然一致。
type UserDolaHandler struct {
	videos *service.DolaVideoService
}

// NewUserDolaHandler 构造用户侧 dola 额度 handler。
func NewUserDolaHandler(videos *service.DolaVideoService) *UserDolaHandler {
	return &UserDolaHandler{videos: videos}
}

// userDolaCapacityResponse 是响应体。
//
// 直接复用 service.DolaCapacity：字段形状在 service 层是单一真相源，
// 这里再包一层 DTO 只会制造「两处定义漂移」的机会。
type userDolaCapacityResponse = service.DolaCapacity

// GetMyDolaCapacity GET /user/dola/capacity
//
// 返回当前登录用户的 dola 当日剩余生成能力：还能生成几条、几点重置、
// 有几个任务在飞。
//
// groupID 恒传 nil（平台级池）而不是让前端指定：
//  1. 前端无从得知「我该按哪个分组算」——面板用户可能同时能进多个分组，
//     传哪个都是猜；2) 让前端传分组等于让它能挑一个自己没有权限的分组
//     去问额度，是个越权读取面。
//
// 用户真正有意义的答案是聚合口径的「我还能生成几次」。
//
// 【依赖的不变量】这个口径必须与**客户端实际提交时**用的一致，否则会
// 出现「查到的数字与能不能提交互相打架」：
// 若客户端日后改用一把**带 GroupID 的 API Key** 调网关，提交路径走的是
// dolaCapacityForKey（按 apiKey.GroupID 取池），而这里算的是平台全池
// ——用户会看到「还能出 4 条」但实际只剩 2 条可用，撞 ErrDolaDailyLimit。
// 接入带分组 Key 时必须同步把这里改成同一个分组口径。
func (h *UserDolaHandler) GetMyDolaCapacity(c *gin.Context) {
	subject, ok := middleware2.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}

	if h == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")
		return
	}

	capacity, err := h.videos.DolaCapacity(c.Request.Context(), nil)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	// 在飞任务数按**当前用户**统计（并发闸门是按 user_id 判的），
	// 与提交/status 路径保持同一口径。
	inflight := h.videos.DolaUserInflight(c.Request.Context(), subject.UserID)
	capacity.InFlight = inflight

	// 额度还够但闸门满了也要说清楚：否则用户看到「还剩 3 次」却提交失败，
	// 会以为是额度算错了。
	if !capacity.SubmitBlocked && capacity.MaxInflight > 0 && inflight >= capacity.MaxInflight {
		capacity.SubmitBlocked = true
		capacity.SubmitBlockedReason = "当前有视频正在生成中，请等它们出片并结算后再提交"
	}

	response.Success(c, userDolaCapacityResponse(*capacity))
}
