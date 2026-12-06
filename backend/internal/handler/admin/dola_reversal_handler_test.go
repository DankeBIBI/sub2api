//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 这一组锁定 dola 冲正管理端点的**HTTP 契约**：
// 状态码分类、幂等语义、以及响应体形状。
//
// 状态码分类不是形式主义：冲正是资金操作，
//   - 任务不存在退 404，管理员才知道自己输错了 id；
//   - 状态不满足退 409（而不是 400/500），客户端才不会去改参数重试、
//     也不会把一个不可重试的失败混进 500 告警里。
// 分类错了会让真实故障要么被无限重试，要么被告警淹没。

// reversalOutcomeStore 是能驱动 DolaReverseTask 的最小存储实现。
type reversalOutcomeStore struct {
	service.DolaVideoStore

	mu       sync.Mutex
	record   service.DolaVideoTaskRecord
	getErr   error
	claimErr error
	// findErr 让「找不到原计费行」这条路径可测。
	findErr error
	// claimed 模拟 CAS 结果。
	claimed bool
	// applyCalls 记录补偿写入次数。
	applyCalls int
	// reversed 是 CAS 状态。
	reversed bool
	// billedUsage 是原计费行。
	billedUsage *service.DolaBilledUsage
}

func (s *reversalOutcomeStore) GetTask(_ context.Context, _ string) (service.DolaVideoTaskRecord, error) {
	if s.getErr != nil {
		return service.DolaVideoTaskRecord{}, s.getErr
	}

	return s.record, nil
}

func (s *reversalOutcomeStore) ClaimReversal(_ context.Context, _ string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.claimErr != nil {
		return false, s.claimErr
	}
	if !s.record.Billed || s.reversed {
		return false, nil
	}
	s.reversed = true
	s.claimed = true

	return true, nil
}

func (s *reversalOutcomeStore) ReleaseReversal(_ context.Context, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.reversed = false

	return nil
}

func (s *reversalOutcomeStore) FindBilledUsageLog(
	_ context.Context,
	_ string,
) (*service.DolaBilledUsage, error) {
	if s.findErr != nil {
		return nil, s.findErr
	}

	return s.billedUsage, nil
}

func (s *reversalOutcomeStore) ApplyDolaReversal(
	_ context.Context,
	in service.DolaReversalInput,
) (*service.DolaReversalResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.applyCalls++

	return &service.DolaReversalResult{
		RefundedAmount:    in.Amount,
		NewBalance:        50,
		CompensationLogID: 4242,
	}, nil
}

func completedBilledTask() service.DolaVideoTaskRecord {
	return service.DolaVideoTaskRecord{
		TaskID:    "dola_http_ok",
		UserID:    42,
		AccountID: 7,
		Status:    service.DolaVideoStatusCompleted,
		Billed:    true,
		Model:     "dola-seedance-2.0",
	}
}

func newReversalStore() *reversalOutcomeStore {
	return &reversalOutcomeStore{
		record: completedBilledTask(),
		billedUsage: &service.DolaBilledUsage{
			RequestID:  service.StableGrokVideoBillingRequestID("dola_http_ok"),
			UserID:     42,
			APIKeyID:   1,
			AccountID:  7,
			Model:      "dola-seedance-2.0",
			ActualCost: 1.5,
			VideoCount: 1,
		},
	}
}

// newReversalRouter 装配一个只挂载冲正端点的最小路由。
func newReversalRouter(h *DolaHandler) *gin.Engine {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	group := r.Group("/admin/dola/videos")
	group.POST("/:task_id/reverse", h.ReverseTask)

	return r
}

func doReverseRequest(t *testing.T, r *gin.Engine, taskID string) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/admin/dola/videos/"+taskID+"/reverse", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	return rec
}

func decodeReversalBody(t *testing.T, rec *httptest.ResponseRecorder) ReverseTaskResponse {
	t.Helper()

	var envelope struct {
		Data ReverseTaskResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))

	return envelope.Data
}

// newDolaServiceForReversalTest 用导出的构造函数装配 service。
//
// 刻意用 NewDolaVideoService 而不是结构体字面量：service 包的字段是
// 非导出的，字面量在别的包里根本编不过。
func newDolaServiceForReversalTest(store service.DolaVideoStore) *service.DolaVideoService {
	// pool / gateway 传 nil：冲正路径不碰账号池，也不需要定价网关
	//（退款金额取自原用量行，不重新定价）。
	return service.NewDolaVideoService(store, nil, nil)
}

// TestDolaAdminReverseTask_Success 确认成功退款的响应形状。
func TestDolaAdminReverseTask_Success(t *testing.T) {
	store := newReversalStore()
	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(store)})

	rec := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusOK, rec.Code, "body=%s", rec.Body.String())

	body := decodeReversalBody(t, rec)
	require.Equal(t, "dola_http_ok", body.TaskID)
	require.InDelta(t, 1.5, body.RefundedAmount, 1e-9,
		"必须按 actual_cost 全额退回")
	require.Equal(t, int64(4242), body.CompensationLogID)
	require.False(t, body.AlreadyReversed)
	require.Equal(t, 1, store.applyCalls)
}

// TestDolaAdminReverseTask_NotFound 确认任务不存在退 404。
func TestDolaAdminReverseTask_NotFound(t *testing.T) {
	store := newReversalStore()
	store.getErr = service.ErrDolaTaskNotFound

	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(store)})

	rec := doReverseRequest(t, r, "dola_missing")
	require.Equal(t, http.StatusNotFound, rec.Code, "body=%s", rec.Body.String())
}

// TestDolaAdminReverseTask_ConflictOnUnbilled 确认未计费退 409。
func TestDolaAdminReverseTask_ConflictOnUnbilled(t *testing.T) {
	store := newReversalStore()
	store.record.Billed = false

	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(store)})

	rec := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusConflict, rec.Code,
		"条件不满足是 409，不是 400（重试无用）也不是 500（不是服务端故障）")
	require.Zero(t, store.applyCalls, "未计费不得退款")
}

// TestDolaAdminReverseTask_ConflictOnFailedTask 确认失败任务退 409。
func TestDolaAdminReverseTask_ConflictOnFailedTask(t *testing.T) {
	store := newReversalStore()
	store.record.Status = service.DolaVideoStatusFailed

	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(store)})

	rec := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Zero(t, store.applyCalls)
}

// TestDolaAdminReverseTask_ConflictWhenUsageLogMissing 确认找不到原计费行退 409。
func TestDolaAdminReverseTask_ConflictWhenUsageLogMissing(t *testing.T) {
	store := newReversalStore()
	store.findErr = service.ErrDolaUsageLogNotFound

	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(store)})

	rec := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Zero(t, store.applyCalls, "找不到原计费行时不得凭空退款")
}

// TestDolaAdminReverseTask_IdempotentOverHTTP 确认重复调用返回 200 且不再退钱。
//
// 管理员重复点击是常态，第二次必须是安全的 no-op，
// 而不是报错（会诱导客户端无脑重试）或再次退钱。
func TestDolaAdminReverseTask_IdempotentOverHTTP(t *testing.T) {
	store := newReversalStore()
	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(store)})

	first := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusOK, first.Code)

	second := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusOK, second.Code, "重复冲正应是安全的 no-op")

	body := decodeReversalBody(t, second)
	require.True(t, body.AlreadyReversed)
	require.Zero(t, body.RefundedAmount, "重复调用不得再报退款金额")

	store.mu.Lock()
	defer store.mu.Unlock()
	require.Equal(t, 1, store.applyCalls, "补偿流水只能写一次")
}

// TestDolaAdminReverseTask_InternalErrorIs500 确认未知故障退 500。
func TestDolaAdminReverseTask_InternalErrorIs500(t *testing.T) {
	store := newReversalStore()
	store.claimErr = errors.New("db down")

	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(store)})

	rec := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusInternalServerError, rec.Code)
}

// TestDolaAdminReverseTask_EmptyTaskIDIsBadRequest 确认空 id 退 400。
func TestDolaAdminReverseTask_EmptyTaskIDIsBadRequest(t *testing.T) {
	r := newReversalRouter(&DolaHandler{videos: newDolaServiceForReversalTest(newReversalStore())})

	req := httptest.NewRequest(http.MethodPost, "/admin/dola/videos/%20/reverse", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
}

// TestDolaAdminReverseTask_ServiceUnavailable 确认 service 缺失时退 503。
func TestDolaAdminReverseTask_ServiceUnavailable(t *testing.T) {
	r := newReversalRouter(&DolaHandler{})

	rec := doReverseRequest(t, r, "dola_http_ok")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

// TestDolaTaskIDFromPath 确认路径参数解析。
func TestDolaTaskIDFromPath(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Params = gin.Params{{Key: "task_id", Value: "  dola_abc  "}}

	id, ok := dolaTaskIDFromPath(c)
	require.True(t, ok)
	require.Equal(t, "dola_abc", id, "路径参数要 trim")
}

// 确认 response 包在本 handler 里的用法与仓库一致（防重构漂移）。
var _ = response.Success
