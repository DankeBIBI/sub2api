//go:build unit

package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// ensureDolaGroupRepoStub 内嵌既有 GroupRepository stub，只覆写
// EnsureDolaGroup 真正用到的两个方法；其余方法由内嵌 stub 兜底，
// 一旦被意外调用会 panic 暴露，而不是静默通过。
type ensureDolaGroupRepoStub struct {
	*groupRepoStubForAdmin

	active    []Group
	created   *Group
	createErr error
}

func (s *ensureDolaGroupRepoStub) Create(_ context.Context, g *Group) error {
	if s.createErr != nil {
		return s.createErr
	}
	g.ID = 99
	s.created = g

	return nil
}

func (s *ensureDolaGroupRepoStub) ListActive(_ context.Context) ([]Group, error) {
	return s.active, nil
}

func newEnsureDolaGroupService(active []Group) (*AccountService, *ensureDolaGroupRepoStub) {
	repo := &ensureDolaGroupRepoStub{
		groupRepoStubForAdmin: &groupRepoStubForAdmin{},
		active:                active,
	}

	return &AccountService{groupRepo: repo}, repo
}

func TestEnsureDolaGroupReusesExistingDola(t *testing.T) {
	// 已有 dola 分组时必须复用：再建一个会让分组列表出现重复项。
	svc, repo := newEnsureDolaGroupService([]Group{
		{ID: 1, Name: "default", Platform: PlatformAnthropic},
		{ID: 2, Name: "dola-池", Platform: PlatformDola},
	})

	got, err := svc.EnsureDolaGroup(context.Background(), "Dola")
	require.NoError(t, err)
	require.Equal(t, int64(2), got.ID)
	require.Nil(t, repo.created)
}

func TestEnsureDolaGroupReusesSameNameGroup(t *testing.T) {
	// 运营可能已手工建过同名分组：按名字复用，不要重复建。
	svc, repo := newEnsureDolaGroupService([]Group{
		{ID: 7, Name: "Dola", Platform: PlatformAnthropic},
	})

	got, err := svc.EnsureDolaGroup(context.Background(), "Dola")
	require.NoError(t, err)
	require.Equal(t, int64(7), got.ID)
	require.Nil(t, repo.created)
}

func TestEnsureDolaGroupCreatesWhenNoneExists(t *testing.T) {
	// 首次导入、系统里还没有任何可用分组：自动建一个兜底。
	svc, repo := newEnsureDolaGroupService(nil)

	got, err := svc.EnsureDolaGroup(context.Background(), "Dola")
	require.NoError(t, err)
	require.Equal(t, int64(99), got.ID)
	require.NotNil(t, repo.created)
	require.Equal(t, "Dola", repo.created.Name)
	require.Equal(t, PlatformDola, repo.created.Platform)
	require.Equal(t, StatusActive, repo.created.Status)
}

func TestEnsureDolaGroupDoesNotReuseComposite(t *testing.T) {
	// 回归：composite 分组的视频路由只解析 openai/grok，dola 模型名会被
	// 兜底分支吃掉并报「No eligible Grok media accounts」。
	// 因此已有 composite 分组时也必须另建 dola 分组，不能复用。
	svc, repo := newEnsureDolaGroupService([]Group{
		{ID: 3, Name: "mixed", Platform: PlatformComposite},
	})

	got, err := svc.EnsureDolaGroup(context.Background(), "Dola")
	require.NoError(t, err)
	require.Equal(t, int64(99), got.ID)
	require.NotNil(t, repo.created)
	require.Equal(t, PlatformDola, repo.created.Platform)
}

func TestEnsureDolaGroupRejectsBlankName(t *testing.T) {
	svc, _ := newEnsureDolaGroupService(nil)

	_, err := svc.EnsureDolaGroup(context.Background(), "   ")
	require.Error(t, err)
}

func TestEnsureDolaGroupPropagatesCreateError(t *testing.T) {
	// 建组失败必须让导入明确失败：静默建不出分组会让账号建好后无法调度。
	svc, repo := newEnsureDolaGroupService(nil)
	repo.createErr = context.DeadlineExceeded

	_, err := svc.EnsureDolaGroup(context.Background(), "Dola")
	require.Error(t, err)
}

func TestDetectModelPlatformRecognizesDola(t *testing.T) {
	// composite 分组按模型名解析目标平台，dola 模型名必须能被认出来。
	for _, model := range []string{"dola-seedance-2.0", "dola-seedance-2.5", "models/dola-seedance-2.0"} {
		platform, ok := DetectModelPlatform(model)
		require.True(t, ok, model)
		require.Equal(t, PlatformDola, platform, model)
	}
}
