package service

import (
	"context"
	"testing"
)

// capacityBatchAccountRepo 同时实现逐组查询和批量查询，用来对比两种路径的结果，
// 并记录批量查询的调用次数。
type capacityBatchAccountRepo struct {
	AccountRepository
	byGroup    map[int64][]Account
	batchRows  []GroupAccountCapacityRow
	batchErr   error
	batchCalls int
	lastIDs    []int64
}

func (r *capacityBatchAccountRepo) ListSchedulableByGroupID(_ context.Context, groupID int64) ([]Account, error) {
	return r.byGroup[groupID], nil
}

func (r *capacityBatchAccountRepo) ListSchedulableCapacityByGroupIDs(_ context.Context, groupIDs []int64) ([]GroupAccountCapacityRow, error) {
	r.batchCalls++
	r.lastIDs = append([]int64(nil), groupIDs...)
	return r.batchRows, r.batchErr
}

type capacityBatchGroupRepo struct {
	GroupRepository
	activeIDs []int64
	idCalls   int
	listCalls int
}

func (r *capacityBatchGroupRepo) ListActiveIDs(context.Context) ([]int64, error) {
	r.idCalls++
	return r.activeIDs, nil
}

func (r *capacityBatchGroupRepo) ListActive(context.Context) ([]Group, error) {
	r.listCalls++
	groups := make([]Group, 0, len(r.activeIDs))
	for _, id := range r.activeIDs {
		groups = append(groups, Group{ID: id})
	}
	return groups, nil
}

// TestGroupCapacityBatchMatchesPerGroup 证明 V09-AC145：批量汇总与逐组计算一致，
// 且无论分组数量多少都只发起一次批量查询。
func TestGroupCapacityBatchMatchesPerGroup(t *testing.T) {
	t.Parallel()

	accounts := &capacityBatchAccountRepo{
		byGroup: map[int64][]Account{
			1: {
				{ID: 10, Concurrency: 4, Extra: map[string]any{"max_sessions": 2, "base_rpm": 30, "session_idle_timeout_minutes": 10}},
				{ID: 11, Concurrency: 1},
			},
			2: {},
			3: {
				// 账号 10 同时属于分组 3，容量各自计入所在分组。
				{ID: 10, Concurrency: 4, Extra: map[string]any{"max_sessions": 2, "base_rpm": 30, "session_idle_timeout_minutes": 10}},
				{ID: 12, Concurrency: 3, Extra: map[string]any{"base_rpm": 5}},
			},
		},
		batchRows: []GroupAccountCapacityRow{
			{GroupID: 1, AccountID: 10, Concurrency: 4, Extra: map[string]any{"max_sessions": 2, "base_rpm": 30, "session_idle_timeout_minutes": 10}},
			{GroupID: 1, AccountID: 11, Concurrency: 1},
			{GroupID: 3, AccountID: 10, Concurrency: 4, Extra: map[string]any{"max_sessions": 2, "base_rpm": 30, "session_idle_timeout_minutes": 10}},
			// 重复行只计一次。
			{GroupID: 3, AccountID: 10, Concurrency: 4, Extra: map[string]any{"max_sessions": 2, "base_rpm": 30}},
			{GroupID: 3, AccountID: 12, Concurrency: 3, Extra: map[string]any{"base_rpm": 5}},
			// 不在分组清单里的行被忽略。
			{GroupID: 9, AccountID: 99, Concurrency: 100},
		},
	}
	groups := &capacityBatchGroupRepo{activeIDs: []int64{1, 2, 3}}
	concurrency := NewConcurrencyService(nil)
	svc := NewGroupCapacityService(accounts, groups, concurrency, nil, nil)

	got, err := svc.GetAllGroupCapacity(context.Background())
	if err != nil {
		t.Fatalf("GetAllGroupCapacity() error = %v", err)
	}
	if accounts.batchCalls != 1 {
		t.Fatalf("batch query calls = %d, want 1 for %d groups", accounts.batchCalls, len(groups.activeIDs))
	}
	if groups.idCalls != 1 || groups.listCalls != 0 {
		t.Fatalf("group id calls = %d, full list calls = %d, want id-only lookup", groups.idCalls, groups.listCalls)
	}

	// 逐组路径作为基准：仓储不实现批量接口时走原逻辑。
	sequential := NewGroupCapacityService(
		&capacitySequentialAccountRepo{byGroup: accounts.byGroup},
		&capacityBatchGroupRepo{activeIDs: groups.activeIDs},
		concurrency, nil, nil,
	)
	want, err := sequential.GetAllGroupCapacity(context.Background())
	if err != nil {
		t.Fatalf("sequential GetAllGroupCapacity() error = %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("result count = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("group %d batch = %+v, per-group = %+v", want[i].GroupID, got[i], want[i])
		}
	}
}

// capacitySequentialAccountRepo 只实现逐组查询，用来对照批量结果。
type capacitySequentialAccountRepo struct {
	AccountRepository
	byGroup map[int64][]Account
}

func (r *capacitySequentialAccountRepo) ListSchedulableByGroupID(_ context.Context, groupID int64) ([]Account, error) {
	return r.byGroup[groupID], nil
}

func TestGroupCapacityBatchEmptyGroups(t *testing.T) {
	t.Parallel()

	accounts := &capacityBatchAccountRepo{}
	groups := &capacityBatchGroupRepo{}
	svc := NewGroupCapacityService(accounts, groups, nil, nil, nil)

	got, err := svc.GetAllGroupCapacity(context.Background())
	if err != nil {
		t.Fatalf("GetAllGroupCapacity() error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected no summaries, got %+v", got)
	}
	if accounts.batchCalls != 0 {
		t.Fatalf("empty group list must not query accounts, calls = %d", accounts.batchCalls)
	}
}
