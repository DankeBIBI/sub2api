//go:build unit

package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/provider/dola"
	"github.com/stretchr/testify/require"
)

// 这一组是 Submit 的**行为级**测试。
//
// 为什么必须有：dola_model_tiers_test.go 里的纯函数测试全绿，
// 也证明不了 Submit 在提交上游**之前**就拒绝了非法时长。
// 时长校验一旦被挪到 CreateTask 之后（或干脆删掉，因为
// normalizeDolaDuration 看着能兜住），纯函数测试仍然全绿，
// 而线上退化成「用户选 7s 拿到 5s 且无提示」。
// 所以这里断言的是**副作用没发生**，而不只是返回值。

// fakeDolaSubmitStore 记录 Submit 走到哪一步。
type fakeDolaSubmitStore struct {
	// createCalls 记录 CreateTask 被调用次数。
	createCalls int
	// createInputs 保存每次落库的入参。
	createInputs []DolaVideoTaskInput
	// listCalls 记录账号池被查询次数（校验前就该拦下）。
	failCreate error
}

func (f *fakeDolaSubmitStore) CreateTask(
	_ context.Context,
	input DolaVideoTaskInput,
) (DolaVideoTaskRecord, error) {
	f.createCalls++
	f.createInputs = append(f.createInputs, input)

	if f.failCreate != nil {
		return DolaVideoTaskRecord{}, f.failCreate
	}

	return DolaVideoTaskRecord{
		TaskID:          input.TaskID,
		AccountID:       input.AccountID,
		DurationSeconds: input.DurationSeconds,
		UpstreamModel:   input.UpstreamModel,
	}, nil
}

func (f *fakeDolaSubmitStore) GetTask(
	_ context.Context,
	_ string,
) (DolaVideoTaskRecord, error) {
	return DolaVideoTaskRecord{}, nil
}

func (f *fakeDolaSubmitStore) MarkInProgress(_ context.Context, _, _ string) error {
	return nil
}

func (f *fakeDolaSubmitStore) ReassignAccount(_ context.Context, _ string, _ int64) error {
	return nil
}

func (f *fakeDolaSubmitStore) MarkCompleted(
	_ context.Context,
	_ string,
	_ *dola.VideoResult,
	_ int,
) error {
	return nil
}

func (f *fakeDolaSubmitStore) MarkFailed(_ context.Context, _, _ string) error {
	return nil
}

func (f *fakeDolaSubmitStore) MarkPolled(_ context.Context, _ string, _ bool) error {
	return nil
}

func (f *fakeDolaSubmitStore) ClaimBilling(_ context.Context, _ string) (bool, error) {
	return true, nil
}

func (f *fakeDolaSubmitStore) ReleaseBilling(_ context.Context, _ string) error {
	return nil
}

func (f *fakeDolaSubmitStore) DolaDailyUsageCounts(
	_ context.Context,
	_ int64,
	_ string,
) (map[string]int, error) {
	return map[string]int{}, nil
}

func (f *fakeDolaSubmitStore) RecordDolaDailyUsage(
	_ context.Context,
	_ int64,
	_ string,
	_ string,
) error {
	return nil
}

func (f *fakeDolaSubmitStore) UpdateDolaCheckResult(
	_ context.Context,
	_ int64,
	_ map[string]any,
) error {
	return nil
}

// ListTasks 让所有以本 fake 为基座的 store 满足 DolaVideoStore。
//
// 后台任务列表与提交/计费路径无关，因此这里返回空结果而不是 panic：
// 上层若误调了它，最坏结果只是一次空列表，而 panic 会让
// 「加一个 ListTasks 方法」这种无害改动连带打断十几条无关用例。
func (f *fakeDolaSubmitStore) ListTasks(
	_ context.Context,
	_ DolaTaskListFilter,
) ([]DolaVideoTaskRecord, int64, error) {
	return nil, 0, nil
}

// fakeDolaSubmitPool 记录账号池被查询次数。
type fakeDolaSubmitPool struct {
	listCalls int
	accounts  []Account
	listErr   error
}

func (f *fakeDolaSubmitPool) ListDolaAccountsForGroup(
	_ context.Context,
	_ *int64,
) ([]Account, error) {
	f.listCalls++

	if f.listErr != nil {
		return nil, f.listErr
	}

	return f.accounts, nil
}

func (f *fakeDolaSubmitPool) GetAccountByID(_ context.Context, _ int64) (Account, error) {
	return Account{}, nil
}

// newSubmitTestService 造一个只有档位校验会触发的 service。
// 不注入 client：非法时长必须在触碰上游之前就返回。
func newSubmitTestService(store DolaVideoStore, pool DolaVideoAccountPool) *DolaVideoService {
	return &DolaVideoService{
		store: store,
		pool:  pool,
		// 故意不设 newClient：若校验漏了让请求走到提交上游，
		// 这里是 nil 会直接 panic，测试立刻失败而不是静默通过。
		newClient: func() *dola.Client {
			panic("非法时长不应触达创建客户端")
		},
	}
}

// readyDolaAccount 造一个真正可用的 dola 账号。
//
// 必须满足 dolaAccountReady 的全部条件，否则 Submit 会提前返回
// ErrDolaAccountNotReady，测不到真正想验的分支：
//   - Status == active
//   - cookie 含 06 文档 §4.1 的全部必填字段且不处于风控态
//   - device_id / web_id / tea_uuid / web_tab_id 四项齐全
func readyDolaAccount(id int64) Account {
	return Account{
		ID:          id,
		Platform:    PlatformDola,
		Status:      StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			dolaCredentialCookie: "sessionid=a1b2c3d4e5f6; sid_guard=11223344; " +
				"sessionid_ss=a1b2c3d4e5f6; passport_auth_status_ss=f588f838%2Ca732e70fdb0c41443b22d0519e7406d1; " +
				"uid_tt_ss=00112233445566778899aabbccddeeff; odin_tt=ffeeddccbbaa99887766554433221100",
			dolaCredentialDeviceID: "7683341376805570101",
			dolaCredentialWebID:    "7683341618221925895",
			dolaCredentialTeaUUID:  "7683341618221925895",
			dolaCredentialWebTabID: "8affc2c9-9c60-439f-a044-6496726e9baf",
			dolaCredentialRegion:   "HK",
		},
	}
}

func TestSubmitRejectsDurationOutsideTiersBeforeSideEffects(t *testing.T) {
	// 2.0 只有 5s 一档，7s 必须被拒。
	// 关键断言是 createCalls / listCalls 为 0：
	// 校验若挪到落库或查号之后，测试会失败。
	store := &fakeDolaSubmitStore{}
	pool := &fakeDolaSubmitPool{accounts: []Account{readyDolaAccount(1)}}
	svc := newSubmitTestService(store, pool)

	_, err := svc.Submit(context.Background(), SubmitInput{
		UserID:          3,
		Model:           "dola-seedance-2.0",
		Prompt:          "test",
		DurationSeconds: 7,
	})

	require.Error(t, err)
	// %w 链路必须通，否则 handler 的 errors.Is 匹配不到，会退化成 500。
	require.True(t, errors.Is(err, ErrDolaDurationUnsupported), "got %v", err)
	// 错误文案要带上模型与可选档位，用户才知道该改成什么。
	require.Contains(t, err.Error(), "dola-seedance-2.0")
	require.Contains(t, err.Error(), "5s")

	require.Equal(t, 0, store.createCalls, "非法时长不应落库")
	require.Equal(t, 0, pool.listCalls, "非法时长不应查账号池")
}

func TestSubmitRejectsNegativeDuration(t *testing.T) {
	// -1 走 `!= 0` 分支被拒。之前用 `> 0` 判断时它会漏过校验，
	// 再被 normalizeDolaDuration 静默改成 5s。
	store := &fakeDolaSubmitStore{}
	pool := &fakeDolaSubmitPool{accounts: []Account{readyDolaAccount(1)}}
	svc := newSubmitTestService(store, pool)

	_, err := svc.Submit(context.Background(), SubmitInput{
		UserID:          3,
		Model:           "dola-seedance-2.0",
		Prompt:          "test",
		DurationSeconds: -1,
	})

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrDolaDurationUnsupported), "got %v", err)
	require.Equal(t, 0, store.createCalls)
}

func TestSubmitAcceptsZeroDurationAsUnspecified(t *testing.T) {
	// 0 的语义是「未指定」，不是「0 秒」：必须放行到后续流程，
	// 由 normalizeDolaDuration 落成 5s，不能被当成非法值拒掉。
	// 这里 pool 查不到可用号，正好卡在 ErrDolaAccountNotReady，
	// 证明它已经走过了时长校验。
	store := &fakeDolaSubmitStore{}
	pool := &fakeDolaSubmitPool{accounts: nil}
	svc := newSubmitTestService(store, pool)

	_, err := svc.Submit(context.Background(), SubmitInput{
		UserID:          3,
		Model:           "dola-seedance-2.0",
		Prompt:          "test",
		DurationSeconds: 0,
	})

	require.Error(t, err)
	require.False(t, errors.Is(err, ErrDolaDurationUnsupported), "0 表示未指定，不该被拒")
	require.True(t, errors.Is(err, ErrDolaAccountNotReady), "应已通过时长校验，卡在无可用账号")
	require.Equal(t, 1, pool.listCalls)
	require.Equal(t, 0, store.createCalls)
}

func TestSubmitChecksModelBeforeDuration(t *testing.T) {
	// 未知模型必须先被 ErrDolaModelNotSupported 拦掉。
	// 顺序反了的话，7s 会先撞上时长校验，错误信息指向时长而非模型，
	// 用户改了时长还是失败，永远找不到真正原因。
	store := &fakeDolaSubmitStore{}
	pool := &fakeDolaSubmitPool{accounts: []Account{readyDolaAccount(1)}}
	svc := newSubmitTestService(store, pool)

	_, err := svc.Submit(context.Background(), SubmitInput{
		UserID:          3,
		Model:           "dola-seedance-9.9",
		Prompt:          "test",
		DurationSeconds: 7,
	})

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrDolaModelNotSupported), "got %v", err)
	require.False(t, errors.Is(err, ErrDolaDurationUnsupported))
	require.Equal(t, 0, pool.listCalls)
}

func TestSubmitNormalizesModelNameBeforeDurationCheck(t *testing.T) {
	// 大写变体与上游键必须与规范名同结果。
	// 之前 IsDolaDuration 精确匹配 builtinModelTiers，这两种写法查不到
	// 档位直接放行，7s 会直达上游。
	for _, model := range []string{
		"DOLA-SEEDANCE-2.0",
		"seedance_v2.0",
		"  dola-seedance-2.0  ",
	} {
		store := &fakeDolaSubmitStore{}
		pool := &fakeDolaSubmitPool{accounts: []Account{readyDolaAccount(1)}}
		svc := newSubmitTestService(store, pool)

		_, err := svc.Submit(context.Background(), SubmitInput{
			UserID:          3,
			Model:           model,
			Prompt:          "test",
			DurationSeconds: 7,
		})

		require.Error(t, err, model)
		require.True(t, errors.Is(err, ErrDolaDurationUnsupported), "%s: %v", model, err)
		require.Equal(t, 0, store.createCalls, model)
	}
}

func TestSubmitUsesEffectiveTierOverrides(t *testing.T) {
	// 管理员把 2.5 覆盖成 [8,16] 后，内置的 10/15/30 必须变成非法，
	// 且前端按 model_capabilities=[8,16] 下发后提交的 16 必须放行。
	//
	// pool 故意不备可用账号：只要能走到 ErrDolaAccountNotReady，
	// 就证明时长校验已经放行。再往前一步就会 newClient，
	// 而这里没注入 client（见 newSubmitTestService）。
	store := &fakeDolaSubmitStore{}
	pool := &fakeDolaSubmitPool{accounts: nil}
	svc := newSubmitTestService(store, pool)
	svc.resolveTierDurations = func(_ context.Context, model string) []int {
		if model == "dola-seedance-2.5" {
			return []int{8, 16}
		}

		return builtinModelTiers[model].Durations
	}

	_, err := svc.Submit(context.Background(), SubmitInput{
		UserID:          3,
		Model:           "dola-seedance-2.5",
		Prompt:          "test",
		DurationSeconds: 10,
	})
	require.True(t, errors.Is(err, ErrDolaDurationUnsupported), "内置档位不该再放行 10s: %v", err)
	// 错误文案里的可选值必须也来自生效档位，否则用户按提示改成 10 仍然失败。
	require.Contains(t, err.Error(), "8s")
	require.Contains(t, err.Error(), "16s")
	require.NotContains(t, err.Error(), "15s")

	_, err = svc.Submit(context.Background(), SubmitInput{
		UserID:          3,
		Model:           "dola-seedance-2.5",
		Prompt:          "test",
		DurationSeconds: 16,
	})
	require.True(t, errors.Is(err, ErrDolaAccountNotReady), "生效档位里的 16s 应放行到后续流程: %v", err)
	require.False(t, errors.Is(err, ErrDolaDurationUnsupported))
	require.Equal(t, 1, pool.listCalls)
	require.Equal(t, 0, store.createCalls)
}

func TestSubmitRejectsUnsupportedRatio(t *testing.T) {
	// 画幅不做白名单拦截（image2api 同策略），但完全非法的比例
	// 仍应回落默认值而不是原样透传给上游。
	// 这一点由 normalizeDolaRatio 覆盖，本测试只确认 Submit 不因 ratio 报错。
	store := &fakeDolaSubmitStore{}
	pool := &fakeDolaSubmitPool{accounts: nil}
	svc := newSubmitTestService(store, pool)

	_, err := svc.Submit(context.Background(), SubmitInput{
		UserID:          3,
		Model:           "dola-seedance-2.5",
		Prompt:          "test",
		DurationSeconds: 15,
		Ratio:           "9:16",
	})

	require.Error(t, err)
	require.True(t, errors.Is(err, ErrDolaAccountNotReady), "应卡在无账号而非画幅校验: %v", err)
}
