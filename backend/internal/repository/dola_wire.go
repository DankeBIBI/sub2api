package repository

import (
	"context"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// ProvideDolaVideoStore 提供 dola 视频任务存储实现。
func ProvideDolaVideoStore(store *DolaVideoRepository) service.DolaVideoStore {
	return store
}

// ProvideDolaVideoAccountPool 提供 dola 账号候选池实现。
//
// 刻意复用已有的 service.AccountRepository 而不是自己查 ent：
// 账号的可调度性判定（状态、并发、临时不可调度）逻辑集中在仓储里，
// 复刻一份必然出现「后台显示可用但这里选不出来」的不一致。
func ProvideDolaVideoAccountPool(accounts service.AccountRepository) service.DolaVideoAccountPool {
	return &dolaAccountPoolAdapter{
		listByGroupAndPlatform: accounts.ListSchedulableByGroupIDAndPlatform,
		listByPlatform:         accounts.ListSchedulableByPlatform,
		getByID:                accounts.GetByID,
	}
}

// dolaAccountPoolAdapter 实现 dola 账号候选池。
//
// 为什么不用 AccountRepository 直接暴露：dola 的选号逻辑与其它平台不同 ——
// 它不参与并发/权重/亲和性调度，只按「分组范围 + 平台」粗筛，
// 最终可用性由 cookie / 设备指纹 / 每日额度在 service 层判定。
type dolaAccountPoolAdapter struct {
	listByGroupAndPlatform func(ctx context.Context, groupID int64, platform string) ([]service.Account, error)
	listByPlatform         func(ctx context.Context, platform string) ([]service.Account, error)
	getByID                func(ctx context.Context, id int64) (*service.Account, error)
}

// GetAccountByID 按 ID 直查，不做任何可调度性过滤。
//
// 轮询阶段必须用它找回提交时的账号：提交时账号可调度，几分钟后可能已进入
// 临时不可调度 / 限流 / 过载窗口，走 ListSchedulable* 会漏号，
// 让正常出片中的任务被当成「账号已移除」而报错。
func (p *dolaAccountPoolAdapter) GetAccountByID(ctx context.Context, accountID int64) (service.Account, error) {
	acc, err := p.getByID(ctx, accountID)
	if err != nil {
		return service.Account{}, err
	}

	if acc == nil {
		return service.Account{}, errors.New("dola: 账号不存在")
	}

	return *acc, nil
}

// ListDolaAccountsForGroup 返回指定范围内的 dola 账号。
//
// groupID 为 nil 或 <= 0 时退化为平台级池：任务可能是在没有分组上下文的
// 情况下创建的（此时记录里的 group_id 也是空），必须仍能找回账号。
func (p *dolaAccountPoolAdapter) ListDolaAccountsForGroup(ctx context.Context, groupID *int64) ([]service.Account, error) {
	if groupID != nil && *groupID > 0 {
		return p.listByGroupAndPlatform(ctx, *groupID, service.PlatformDola)
	}

	return p.listByPlatform(ctx, service.PlatformDola)
}
