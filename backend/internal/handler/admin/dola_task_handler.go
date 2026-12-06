package admin

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// dolaAdminTaskResponse 是后台任务列表的一行。
//
// 字段刻意做**子集**而不是把 service.DolaVideoTaskRecord 原样序列化：
// 1) VideoURL 是上游带签名的 CDN 直链，含一次性凭证，不该出现在后台列表；
// 2) Prompt 可能很长，列表里只回 200 字符预览，全文由详情端点按需取；
// 3) 命名对齐前端表格列，避免前端自己拼 JSON 字段名。
type dolaAdminTaskResponse struct {
	/** 任务 id（对外 job id） */
	TaskID string `json:"task_id"`
	/** 提交者用户 id */
	UserID int64 `json:"user_id"`
	/** 计费归属的 API Key id；null = 提交时未记录 */
	APIKeyID *int64 `json:"api_key_id"`
	/** 实际建会话的 dola 账号 id */
	AccountID int64 `json:"account_id"`
	/** 所属分组 id */
	GroupID *int64 `json:"group_id"`
	/** 对外模型名 */
	Model string `json:"model"`
	/** 映射后的上游模型键 */
	UpstreamModel string `json:"upstream_model"`
	/** 任务状态：queued / in_progress / completed / failed */
	Status string `json:"status"`
	/** 提示词预览（截断至 200 字符） */
	PromptPreview string `json:"prompt_preview"`
	/** 提示词完整长度，列表不返回全文 */
	PromptLength int `json:"prompt_length"`
	/** 画幅比例，如 16:9 */
	Ratio string `json:"ratio"`
	/** 提交时请求的时长（秒） */
	DurationSeconds int `json:"duration_seconds"`
	/** 出片实际时长（秒），未出片时为 0 */
	OutputDuration float64 `json:"output_duration"`
	/** 实际出片宽 */
	Width int `json:"width"`
	/** 实际出片高 */
	Height int `json:"height"`
	/** 出片尺寸标签，如 720p */
	Size string `json:"size"`
	/** 提交后上游回报的剩余额度；-1 表示未知 */
	RemainingQuota int `json:"remaining_quota"`
	/** 失败原因；成功时为空 */
	LastErrorMessage string `json:"last_error_message"`
	/** 连续轮询失败次数 */
	PollFailures int `json:"poll_failures"`
	/** 是否已计费 */
	Billed bool `json:"billed"`
	/** 计费是否已冲正（退款） */
	Reversed bool `json:"reversed"`
	/** 计费分辨率档位快照 */
	BillingResolution string `json:"billing_resolution"`
	/** 提交时刻（定价锚点） */
	CreatedAtUnixMilli int64 `json:"created_at_unix_milli"`
	/** 落库创建时间 */
	CreatedAt string `json:"created_at"`
	/** 出片完成时间；未完成时为空 */
	CompletedAt string `json:"completed_at"`
}

// dolaPromptPreviewLimit 是列表里提示词预览的截断长度。
const dolaPromptPreviewLimit = 200

// dolaAdminTaskFromService 把 service 快照转成列表行。
func dolaAdminTaskFromService(record service.DolaVideoTaskRecord) dolaAdminTaskResponse {
	preview := record.Prompt
	if runes := []rune(record.Prompt); len(runes) > dolaPromptPreviewLimit {
		preview = string(runes[:dolaPromptPreviewLimit]) + "…"
	}

	out := dolaAdminTaskResponse{
		TaskID:             record.TaskID,
		UserID:             record.UserID,
		APIKeyID:           record.APIKeyID,
		AccountID:          record.AccountID,
		GroupID:            record.GroupID,
		Model:              record.Model,
		UpstreamModel:      record.UpstreamModel,
		Status:             record.Status,
		PromptPreview:      preview,
		PromptLength:       len([]rune(record.Prompt)),
		Ratio:              record.Ratio,
		DurationSeconds:    record.DurationSeconds,
		OutputDuration:     record.OutputDuration,
		Width:              record.Width,
		Height:             record.Height,
		Size:               record.Size,
		RemainingQuota:     record.RemainingQuota,
		LastErrorMessage:   record.LastErrorMessage,
		PollFailures:       record.PollFailures,
		Billed:             record.Billed,
		Reversed:           record.Reversed,
		BillingResolution:  record.BillingResolution,
		CreatedAtUnixMilli: record.CreatedAtUnixMilli,
		CreatedAt:          record.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
	}

	if record.CompletedAt != nil {
		out.CompletedAt = record.CompletedAt.Format("2006-01-02T15:04:05Z07:00")
	}

	return out
}

// dolaBoolQuery 解析三态布尔参数。
//
// 返回 (nil, false) 表示「未传」；(nil, true) 表示「传了但值非法」——
// 非法值必须报错而不是当 false 处理，否则管理员筛「未计费」时
// 拼错的状态码会静默变成筛「已计费」，结果完全相反。
func dolaBoolQuery(raw string) (*bool, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return nil, false
	}

	parsed, err := strconv.ParseBool(v)
	if err != nil {
		return nil, true
	}

	return &parsed, false
}

// dolaIntQuery 解析正整数参数。
//
// 返回 (0, false) 表示「未传，按不过滤处理」；
// 返回 (0, true) 表示「传了但值非法」——非法必须让调用方报 400，
// 不能静默归 0：管理员筛「账号 15」时把 id 写错，会看到**全量**数据，
// 并据此得出「这个账号今天没有失败任务」的错误结论。
//
// 0 本身是合法的 id（不过 id 列是自增序列，现实中从 1 开始），
// 因此把它归入「不过滤」而不是报错，与真实业务无冲突。
func dolaIntQuery(raw string) (int64, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return 0, false
	}

	parsed, err := strconv.ParseInt(v, 10, 64)
	if err != nil || parsed < 0 {
		return 0, true
	}

	return parsed, false
}

// ListTasks 分页查询 dola 视频任务。
//
// GET /api/v1/admin/dola/tasks
//
// 这是后台 dola 管理页的主数据源：任务状态、失败原因、计费状态全在这里，
// 不需要再去「使用记录 → 错误请求」里靠时间窗口猜。
func (h *DolaHandler) ListTasks(c *gin.Context) {
	if h == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")

		return
	}

	page, pageSize := response.ParsePagination(c)

	filter := service.DolaTaskListFilter{
		Status:   strings.TrimSpace(c.Query("status")),
		Model:    strings.TrimSpace(c.Query("model")),
		Query:    strings.TrimSpace(c.Query("q")),
		Page:     page,
		PageSize: pageSize,
	}

	// 四个归属 id 逐个校验：任一非法即 400，不静默降级为「不过滤」。
	// 先统一校验再赋值，避免出现「校验了一半就把值写进 filter」的中间态。
	for _, name := range []string{"user_id", "account_id", "api_key_id", "group_id"} {
		if _, invalid := dolaIntQuery(c.Query(name)); invalid {
			response.BadRequest(c, "Invalid "+name)

			return
		}
	}

	filter.UserID, _ = dolaIntQuery(c.Query("user_id"))
	filter.AccountID, _ = dolaIntQuery(c.Query("account_id"))
	filter.APIKeyID, _ = dolaIntQuery(c.Query("api_key_id"))
	filter.GroupID, _ = dolaIntQuery(c.Query("group_id"))

	// 时间区间：两个都是可选的，单边传也生效。
	//
	// 格式非法时必须报错而不是静默忽略：管理员筛「今天」却因为时区写错
	// 而拿到全量数据，会得出「今天没有失败任务」的错误结论。
	if raw := strings.TrimSpace(c.Query("start_time")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			response.BadRequest(c, "Invalid start_time, use RFC3339")

			return
		}
		filter.StartTime = &parsed
	}
	if raw := strings.TrimSpace(c.Query("end_time")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			response.BadRequest(c, "Invalid end_time, use RFC3339")

			return
		}
		filter.EndTime = &parsed
	}

	if billed, invalid := dolaBoolQuery(c.Query("billed")); invalid {
		response.BadRequest(c, "Invalid billed, use true or false")
		return
	} else if billed != nil {
		filter.Billed = billed
	}

	if reversed, invalid := dolaBoolQuery(c.Query("reversed")); invalid {
		response.BadRequest(c, "Invalid reversed, use true or false")
		return
	} else if reversed != nil {
		filter.Reversed = reversed
	}

	result, err := h.videos.ListAdminTasks(c.Request.Context(), filter)
	if err != nil {
		response.ErrorFrom(c, err)

		return
	}

	items := make([]dolaAdminTaskResponse, 0, len(result.Items))
	for _, record := range result.Items {
		items = append(items, dolaAdminTaskFromService(record))
	}

	response.Paginated(c, items, result.Total, result.Page, result.PageSize)
}

// dolaAdminCapacityOverviewResponse 是 admin 额度概览的响应体。
//
// 直接复用 service 的类型：字段形状在 service 层是单一真相源，
// 包一层 DTO 只会多出「两处定义漂移」的机会。
type dolaAdminCapacityOverviewResponse = service.DolaAdminCapacityOverview

// GetCapacityOverview 返回管理员视角的 dola 当日额度概览。
//
// GET /api/v1/admin/dola/capacity-overview
//
// 与用户侧 GET /user/dola/capacity 的差别是**账号粒度**：这里能看到
// 逐账号的已用/剩余，以及「总共有几个号、其中几个还能用」——
// 后者正是用户报「今天生成不了」时管理员第一时间要判断的信息
// （是额度用完了，还是 cookie 全过期了）。
func (h *DolaHandler) GetCapacityOverview(c *gin.Context) {
	if h == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")

		return
	}

	// group_id 可选：留空按平台级池统计（与用户侧口径一致）。
	var groupID *int64
	if parsed, invalid := dolaIntQuery(c.Query("group_id")); invalid {
		response.BadRequest(c, "Invalid group_id")

		return
	} else if parsed > 0 {
		groupID = &parsed
	}

	overview, err := h.videos.DolaAdminOverview(c.Request.Context(), groupID)
	if err != nil {
		response.ErrorFrom(c, err)

		return
	}

	response.Success(c, dolaAdminCapacityOverviewResponse(*overview))
}

// GetTasksByIDs 批量按 task_id 取任务。
//
// GET /api/v1/admin/dola/tasks/by-ids?ids=a,b,c
//
// 给「错误日志 → 关联任务」的下钻用：ops_error_logs 里没有 dola 的 task_id，
// 管理员拿到错误后只能手工粘 task_id 到列表里搜，这个端点让页面能一次取全。
func (h *DolaHandler) GetTasksByIDs(c *gin.Context) {
	if h == nil || h.videos == nil {
		response.Error(c, http.StatusServiceUnavailable, "Dola service not available")

		return
	}

	raw := strings.TrimSpace(c.Query("ids"))
	if raw == "" {
		response.BadRequest(c, "ids is required")

		return
	}

	parts := strings.Split(raw, ",")
	taskIDs := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			taskIDs = append(taskIDs, trimmed)
		}
	}

	records, err := h.videos.ListAdminTasksByIDs(c.Request.Context(), taskIDs)
	if err != nil {
		response.ErrorFrom(c, err)

		return
	}

	items := make([]dolaAdminTaskResponse, 0, len(records))
	for _, record := range records {
		items = append(items, dolaAdminTaskFromService(record))
	}

	response.Success(c, items)
}
