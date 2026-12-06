//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 这一组覆盖后台任务列表（ListAdminTasks / ListAdminTasksByIDs）。
//
// 关注点全是**分页归一化与入参清洗**——这两处一旦写错，
// 表现是「翻页翻出重复行」或「传 200 个 id 把数据库拖慢」，
// 而不是一个能一眼看出的报错。

// dolaListTasksStore 是一个只覆盖 ListTasks 的 store。
//
// 内嵌 fakeDolaSubmitStore 拿到 DolaVideoStore 的其余方法，
// 只覆盖 ListTasks——只有它会被这条路径调用。
type dolaListTasksStore struct {
	fakeDolaSubmitStore

	// captured 保存最近一次 ListTasks 收到的过滤条件，用于断言归一化结果。
	captured DolaTaskListFilter
	// callCount 记录 ListTasks 被调用次数。
	callCount int
	// records 是查询结果。
	records []DolaVideoTaskRecord
	// total 是结果总数。
	total int64
}

func (f *dolaListTasksStore) ListTasks(
	_ context.Context,
	filter DolaTaskListFilter,
) ([]DolaVideoTaskRecord, int64, error) {
	f.callCount++
	f.captured = filter

	return f.records, f.total, nil
}

func TestListAdminTasksNormalizesInvalidPagination(t *testing.T) {
	// Page<=0 / PageSize<=0 必须归一到合法值：
	// OFFSET (page-1)*pageSize 在 page=0 时是负数，Postgres 直接报错。
	store := &dolaListTasksStore{}
	svc := NewDolaVideoService(store, nil, nil)

	page, err := svc.ListAdminTasks(context.Background(), DolaTaskListFilter{
		Page:     0,
		PageSize: -5,
	})
	require.NoError(t, err)
	require.Equal(t, 1, page.Page)
	require.Equal(t, dolaDefaultAdminPageSize, page.PageSize)

	// 回显必须也是归一后的值，否则前端翻页器算出的总页数与服务端对不上。
	require.Equal(t, 1, store.captured.Page)
	require.Equal(t, dolaDefaultAdminPageSize, store.captured.PageSize)
}

func TestListAdminTasksClampsOversizedPageSize(t *testing.T) {
	// 超大 pageSize 必须被截断：管理端表格不分页渲染大结果集会卡死浏览器。
	store := &dolaListTasksStore{}
	svc := NewDolaVideoService(store, nil, nil)

	page, err := svc.ListAdminTasks(context.Background(), DolaTaskListFilter{
		Page:     1,
		PageSize: 100000,
	})
	require.NoError(t, err)
	require.Equal(t, dolaMaxAdminPageSize, page.PageSize)
}

func TestListAdminTasksClampsOversizedPage(t *testing.T) {
	// 页码也必须有上限：Postgres 的 OFFSET 没有护栏，
	// ?page=999999999 会生成 OFFSET 2e10，数据库仍要扫描并丢弃前 N 行，
	// 一次请求就能把连接池打满。
	store := &dolaListTasksStore{}
	svc := NewDolaVideoService(store, nil, nil)

	page, err := svc.ListAdminTasks(context.Background(), DolaTaskListFilter{
		Page: 999999999,
	})
	require.NoError(t, err)
	require.Equal(t, dolaMaxAdminPage, page.Page)
	require.Equal(t, dolaMaxAdminPage, store.captured.Page)
}

func TestListAdminTasksPassesFiltersThrough(t *testing.T) {
	// 过滤条件必须原样透传给仓储，不能在 service 层悄悄丢掉。
	store := &dolaListTasksStore{}
	svc := NewDolaVideoService(store, nil, nil)

	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	billed := true

	_, err := svc.ListAdminTasks(context.Background(), DolaTaskListFilter{
		Status:    DolaVideoStatusFailed,
		UserID:    3,
		AccountID: 15,
		Model:     "dola-seedance-2.5",
		Query:     "猫",
		Billed:    &billed,
		StartTime: &start,
	})
	require.NoError(t, err)

	require.Equal(t, DolaVideoStatusFailed, store.captured.Status)
	require.EqualValues(t, 3, store.captured.UserID)
	require.EqualValues(t, 15, store.captured.AccountID)
	require.Equal(t, "dola-seedance-2.5", store.captured.Model)
	require.Equal(t, "猫", store.captured.Query)
	require.NotNil(t, store.captured.Billed)
	require.True(t, *store.captured.Billed)
	require.NotNil(t, store.captured.StartTime)
}

func TestListAdminTasksByIDsDropsBlankAndDuplicateIDs(t *testing.T) {
	// 空串/纯空白/重复项必须先剔掉：
	// 直接把原始 slice 丢给 IN 查询会生成 IN ('', '')，既浪费索引又难排查。
	store := &dolaListTasksStore{
		records: []DolaVideoTaskRecord{
			{TaskID: "dola_a"},
			{TaskID: "dola_b"},
		},
		total: 2,
	}
	svc := NewDolaVideoService(store, nil, nil)

	items, err := svc.ListAdminTasksByIDs(context.Background(), []string{
		"dola_a", "", "   ", "dola_b", "dola_a",
	})
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.Equal(t, []string{"dola_a", "dola_b"}, store.captured.TaskIDs)
}

func TestListAdminTasksByIDsKeepsRequestOrder(t *testing.T) {
	// SQL 的 IN 查询不保证返回顺序，但前端需要按自己给的顺序对账。
	store := &dolaListTasksStore{
		// 故意让仓储返回顺序与请求顺序相反。
		records: []DolaVideoTaskRecord{
			{TaskID: "dola_b"},
			{TaskID: "dola_a"},
		},
		total: 2,
	}
	svc := NewDolaVideoService(store, nil, nil)

	items, err := svc.ListAdminTasksByIDs(context.Background(), []string{"dola_a", "dola_b"})
	require.NoError(t, err)
	require.Len(t, items, 2)
	require.Equal(t, "dola_a", items[0].TaskID)
	require.Equal(t, "dola_b", items[1].TaskID)
}

func TestListAdminTasksByIDsShortCircuitsOnEmptyInput(t *testing.T) {
	// 全空输入直接短路，不打仓储：
	// 否则每次都发一次必然为空的 SQL，纯属浪费。
	store := &dolaListTasksStore{}
	svc := NewDolaVideoService(store, nil, nil)

	items, err := svc.ListAdminTasksByIDs(context.Background(), []string{"", "  "})
	require.NoError(t, err)
	require.Empty(t, items)
	require.Zero(t, store.callCount)
}

func TestListAdminTasksByIDsSkipsMissingIDs(t *testing.T) {
	// 查不到的 id 直接缺席，不返回空对象占位：
	// 返回空壳会让前端拿到一个「看起来存在但字段全空」的任务。
	store := &dolaListTasksStore{
		records: []DolaVideoTaskRecord{{TaskID: "dola_a"}},
		total:   1,
	}
	svc := NewDolaVideoService(store, nil, nil)

	items, err := svc.ListAdminTasksByIDs(context.Background(), []string{"dola_a", "dola_missing"})
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, "dola_a", items[0].TaskID)
}
