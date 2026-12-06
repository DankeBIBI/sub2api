//go:build unit

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 这一组锁定 dola 额度信息在**任务响应**里的挂载方式。
//
// 为什么不单独注册一个 /capacity 端点：路由注册在
// internal/server/routes/gateway.go，不在本任务的可改文件范围内。
// 任务响应（GET /v1/videos/{id}）本来就是用户提交后一定会再查一次的接口，
// 把额度挂在上面，用户零额外请求就能看到「还剩几次」。

// capacityStoreStub 是额度查询用的最小存储实现。
//
// 内嵌 DolaVideoStore 而不是逐个实现：额度视图只用到
// DolaDailyUsageCounts / CountUserInflightTasks 两个方法，
// 其余方法在这里永远不会被调用，内嵌可以让本文件聚焦于被测行为。
type capacityStoreStub struct {
	service.DolaVideoStore

	// counts 是 accountID → upstreamModel → 已用次数。
	counts map[int64]map[string]int
	// inflight 是 CountUserInflightTasks 返回值。
	inflight int
}

func (s *capacityStoreStub) DolaDailyUsageCounts(
	_ context.Context,
	accountID int64,
	_ string,
) (map[string]int, error) {
	return s.counts[accountID], nil
}

func (s *capacityStoreStub) CountUserInflightTasks(_ context.Context, _ int64) (int, error) {
	return s.inflight, nil
}

// dolaAccountPoolStub 返回固定账号。
type dolaAccountPoolStub struct {
	accounts []service.Account
}

func (s *dolaAccountPoolStub) ListDolaAccountsForGroup(
	_ context.Context,
	_ *int64,
) ([]service.Account, error) {
	return s.accounts, nil
}

func (s *dolaAccountPoolStub) GetAccountByID(_ context.Context, _ int64) (service.Account, error) {
	return service.Account{}, nil
}

func readyDolaAccountForCapacity(id int64) service.Account {
	return service.Account{
		ID:          id,
		Platform:    service.PlatformDola,
		Status:      service.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"dola_cookie": "sessionid=a1b2c3d4e5f6; sid_guard=11223344; " +
				"sessionid_ss=a1b2c3d4e5f6; passport_auth_status_ss=f588f838%2Ca732e70fdb0c41443b22d0519e7406d1; " +
				"uid_tt_ss=00112233445566778899aabbccddeeff; odin_tt=ffeeddccbbaa99887766554433221100",
			"dola_device_id":  "7683341376805570101",
			"dola_web_id":     "7683341618221925895",
			"dola_tea_uuid":   "7683341618221925895",
			"dola_web_tab_id": "8affc2c9-9c60-439f-a044-6496726e9baf",
		},
	}
}

func newCapacityDolaService(store service.DolaVideoStore, accounts []service.Account) *service.DolaVideoService {
	return service.NewDolaVideoService(store, &dolaAccountPoolStub{accounts: accounts}, nil)
}

// TestDolaVideoObject_OmitsCapacityWhenNil 确认不传额度时保持纯 OpenAI 形状。
//
// 这是给不认识 dola 的客户端的兼容保证：多出来的字段不能污染
// 标准任务对象。
func TestDolaVideoObject_OmitsCapacityWhenNil(t *testing.T) {
	obj := dolaVideoObject(service.DolaVideoTaskRecord{
		TaskID: "dola_x",
		Status: service.DolaVideoStatusQueued,
	}, nil)

	_, has := obj["dola_capacity"]
	require.False(t, has, "未传额度时不得凭空多出字段")
	require.Equal(t, "video", obj["object"])
}

// TestDolaVideoObject_AttachesCapacity 确认传入额度时正确挂载。
func TestDolaVideoObject_AttachesCapacity(t *testing.T) {
	capacity := &service.DolaCapacity{
		Day:         "2026-03-15",
		MaxInflight: 3,
		InFlight:    1,
		Models: []service.DolaModelCapacity{
			{Model: "dola-seedance-2.0", Limit: 4, Used: 1, Remaining: 3, Available: true},
		},
	}

	obj := dolaVideoObject(service.DolaVideoTaskRecord{
		TaskID: "dola_x",
		Status: service.DolaVideoStatusQueued,
	}, capacity)

	attached, ok := obj["dola_capacity"]
	require.True(t, ok, "传入额度时必须挂载")

	raw, err := json.Marshal(attached)
	require.NoError(t, err)

	var decoded service.DolaCapacity
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Equal(t, "2026-03-15", decoded.Day)
	require.Len(t, decoded.Models, 1)
	require.Equal(t, 3, decoded.Models[0].Remaining)
}

// TestDolaCapacity_DoesNotLeakOtherUsersOrAccounts 是防泄漏回归锁。
//
// 额度视图只能反映「调用方自己还能生成几次」，
// 绝不能带上 account id / cookie / 其它用户的信息。
func TestDolaCapacity_DoesNotLeakOtherUsersOrAccounts(t *testing.T) {
	store := &capacityStoreStub{
		counts: map[int64]map[string]int{
			1: {dola.ModelSeedance: 1},
		},
		inflight: 1,
	}

	svc := newCapacityDolaService(store, []service.Account{
		readyDolaAccountForCapacity(1),
	})

	capacity, err := svc.DolaCapacity(t.Context(), nil)
	require.NoError(t, err)
	capacity.InFlight = store.inflight

	raw, err := json.Marshal(capacity)
	require.NoError(t, err)

	body := string(raw)
	for _, forbidden := range []string{"account_id", "accountId", "cookie", "device", "user_id"} {
		require.NotContains(t, body, forbidden,
			"额度视图不得泄漏内部标识（%s）", forbidden)
	}
}

// TestDolaService_DolaUserInflightUsesCallerScope 确认在飞数按调用者统计。
func TestDolaService_DolaUserInflightUsesCallerScope(t *testing.T) {
	store := &capacityStoreStub{inflight: 2}
	svc := newCapacityDolaService(store, nil)

	require.Equal(t, 2, svc.DolaUserInflight(t.Context(), 42))
}

// TestDolaWriteServiceError_MapsInFlightLimitTo429 确认新错误码映射。
//
// 客户端靠这个区分「等几分钟」与「今天到此为止」。
func TestDolaWriteServiceError_MapsInFlightLimitTo429(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	h := &DolaVideoHandler{}

	h.writeServiceError(c, service.ErrDolaInFlightLimit)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)

	var body struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.Equal(t, "rate_limit_error", body.Error.Type)
}

// TestDolaWriteServiceError_MapsNotFoundTo404 确认既有映射未被破坏。
func TestDolaWriteServiceError_MapsNotFoundTo404(t *testing.T) {
	gin.SetMode(gin.TestMode)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	h := &DolaVideoHandler{}

	h.writeServiceError(c, service.ErrDolaTaskNotFound)

	require.Equal(t, http.StatusNotFound, rec.Code)
}

// 确认本文件用到的 middleware 包确实被引用（防 import 被误删后静默通过）。
var _ = middleware.GetAPIKeyFromContext

var _ = time.Now
