package service

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type bulkActionSubscriptionRepo struct {
	UserSubscriptionRepository
	subscriptions map[int64]*UserSubscription
	deleted       map[int64]bool
	mutations     []int64
	lockReads     int
	afterMutation func()
}

func (r *bulkActionSubscriptionRepo) GetByID(_ context.Context, id int64) (*UserSubscription, error) {
	sub := r.subscriptions[id]
	if sub == nil || r.deleted[id] {
		return nil, ErrSubscriptionNotFound
	}
	cp := *sub
	return &cp, nil
}

func (r *bulkActionSubscriptionRepo) GetByIDForUpdate(ctx context.Context, id int64) (*UserSubscription, error) {
	r.lockReads++
	return r.GetByID(ctx, id)
}

func (r *bulkActionSubscriptionRepo) mutated(id int64) {
	r.mutations = append(r.mutations, id)
	if r.afterMutation != nil {
		r.afterMutation()
	}
}

func (r *bulkActionSubscriptionRepo) ExtendExpiry(_ context.Context, id int64, expiresAt time.Time) error {
	r.subscriptions[id].ExpiresAt = expiresAt
	r.mutated(id)
	return nil
}

func (r *bulkActionSubscriptionRepo) UpdateStatus(_ context.Context, id int64, status string) error {
	r.subscriptions[id].Status = status
	return nil
}

func (r *bulkActionSubscriptionRepo) ResetDailyUsage(_ context.Context, id int64, _ *time.Time, newWindowStart time.Time) error {
	sub := r.subscriptions[id]
	sub.DailyUsageUSD = 0
	sub.DailyWindowStart = &newWindowStart
	r.mutated(id)
	return nil
}

func (r *bulkActionSubscriptionRepo) ResetWeeklyUsage(_ context.Context, id int64, _ *time.Time, newWindowStart time.Time) error {
	sub := r.subscriptions[id]
	sub.WeeklyUsageUSD = 0
	sub.WeeklyWindowStart = &newWindowStart
	r.mutated(id)
	return nil
}

func (r *bulkActionSubscriptionRepo) ResetMonthlyUsage(_ context.Context, id int64, _ *time.Time, newWindowStart time.Time) error {
	sub := r.subscriptions[id]
	sub.MonthlyUsageUSD = 0
	sub.MonthlyWindowStart = &newWindowStart
	r.mutated(id)
	return nil
}

func (r *bulkActionSubscriptionRepo) ResetUsageWindows(_ context.Context, id int64, resetDaily, resetWeekly, resetMonthly bool, dailyStart, rollingStart time.Time) error {
	sub := r.subscriptions[id]
	if resetDaily {
		sub.DailyUsageUSD = 0
		t := dailyStart
		sub.DailyWindowStart = &t
	}
	if resetWeekly {
		sub.WeeklyUsageUSD = 0
		t := rollingStart
		sub.WeeklyWindowStart = &t
	}
	if resetMonthly {
		sub.MonthlyUsageUSD = 0
		t := rollingStart
		sub.MonthlyWindowStart = &t
	}
	r.mutated(id)
	return nil
}

func (r *bulkActionSubscriptionRepo) Delete(_ context.Context, id int64) error {
	if r.deleted == nil {
		r.deleted = make(map[int64]bool)
	}
	r.deleted[id] = true
	r.mutated(id)
	return nil
}

func TestSubscriptionBulkAction_PartialSuccessAndDeduplication(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action string
		days   int
	}{
		{name: "extend_positive", action: "extend", days: 7},
		{name: "extend_negative", action: "extend", days: -5},
		{name: "reset_quota", action: "reset_quota"},
		{name: "revoke", action: "revoke"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expiresAt := time.Now().AddDate(0, 0, 30)
			repo := &bulkActionSubscriptionRepo{subscriptions: map[int64]*UserSubscription{}}
			for _, id := range []int64{1, 2, 3} {
				repo.subscriptions[id] = &UserSubscription{
					ID:              id,
					UserID:          id,
					GroupID:         10,
					Status:          SubscriptionStatusActive,
					ExpiresAt:       expiresAt,
					DailyUsageUSD:   2,
					WeeklyUsageUSD:  5,
					MonthlyUsageUSD: 8,
				}
			}
			svc := NewSubscriptionService(nil, repo, nil, nil, nil)
			t.Cleanup(svc.Stop)

			result, err := svc.BulkSubscriptionAction(context.Background(), &BulkSubscriptionActionInput{
				SubscriptionIDs: []int64{2, 404, 1, 3, 2, 404},
				Action:          tc.action,
				Days:            tc.days,
				Daily:           true,
				Weekly:          true,
			})
			require.NoError(t, err)
			require.Equal(t, 3, result.SuccessCount)
			require.Equal(t, 1, result.FailedCount)
			require.Equal(t, []BulkSubscriptionActionItemResult{
				{SubscriptionID: 2, Success: true},
				{SubscriptionID: 404, Error: "subscription not found"},
				{SubscriptionID: 1, Success: true},
				{SubscriptionID: 3, Success: true},
			}, result.Results)

			if tc.action == "extend" {
				// 3 unique existing + 1 missing = 4 GetByIDForUpdate lock reads
				require.Equal(t, 4, repo.lockReads)
			}
			for _, sub := range repo.subscriptions {
				switch tc.action {
				case "extend":
					require.Equal(t, expiresAt.AddDate(0, 0, tc.days), sub.ExpiresAt)
				case "reset_quota":
					require.Zero(t, sub.DailyUsageUSD)
					require.Zero(t, sub.WeeklyUsageUSD)
					require.Equal(t, float64(8), sub.MonthlyUsageUSD)
				case "revoke":
					require.True(t, repo.deleted[sub.ID])
				}
			}
		})
	}
}

func TestSubscriptionBulkAction_ValidatesBeforeAnyRepositoryAccess(t *testing.T) {
	tooMany := make([]int64, MaxBulkSubscriptionActions+1)
	for i := range tooMany {
		tooMany[i] = int64(i + 1)
	}
	exactMax := make([]int64, MaxBulkSubscriptionActions)
	for i := range exactMax {
		exactMax[i] = int64(i + 1)
	}
	require.Equal(t, 500, MaxBulkSubscriptionActions)
	require.NoError(t, (&BulkSubscriptionActionInput{SubscriptionIDs: exactMax, Action: "revoke"}).Validate())

	for name, input := range map[string]*BulkSubscriptionActionInput{
		"nil":              nil,
		"empty IDs":        {Action: "revoke"},
		"501 IDs":          {SubscriptionIDs: tooMany, Action: "revoke"},
		"invalid later ID": {SubscriptionIDs: []int64{1, 0}, Action: "revoke"},
		"negative ID":      {SubscriptionIDs: []int64{1, -1}, Action: "revoke"},
		"unknown action":   {SubscriptionIDs: []int64{1}, Action: "delete"},
		"restore action":   {SubscriptionIDs: []int64{1}, Action: "restore"},
		"missing action":   {SubscriptionIDs: []int64{1}},
		"zero adjustment":  {SubscriptionIDs: []int64{1}, Action: "extend"},
		"large adjustment": {SubscriptionIDs: []int64{1}, Action: "extend", Days: MaxValidityDays + 1},
		"small adjustment": {SubscriptionIDs: []int64{1}, Action: "extend", Days: -MaxValidityDays - 1},
		"no reset windows": {SubscriptionIDs: []int64{1}, Action: "reset_quota"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := &SubscriptionService{}
			result, err := svc.BulkSubscriptionAction(context.Background(), input)
			require.Error(t, err)
			require.Equal(t, 400, infraerrors.Code(err))
			require.Nil(t, result)
		})
	}
	for _, days := range []int{-MaxValidityDays, -1, 1, MaxValidityDays} {
		input := BulkSubscriptionActionInput{SubscriptionIDs: []int64{1}, Action: "extend", Days: days}
		require.NoError(t, input.Validate())
	}
}

func TestSubscriptionBulkAction_CancellationPreservesCompletedResults(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	repo := &bulkActionSubscriptionRepo{
		subscriptions: map[int64]*UserSubscription{1: {ID: 1, UserID: 1, GroupID: 10}},
		afterMutation: cancel,
	}
	svc := NewSubscriptionService(nil, repo, nil, nil, nil)
	t.Cleanup(svc.Stop)
	result, err := svc.BulkSubscriptionAction(ctx, &BulkSubscriptionActionInput{SubscriptionIDs: []int64{1, 2, 3}, Action: "revoke"})
	require.NoError(t, err)
	require.Equal(t, 1, result.SuccessCount)
	require.Equal(t, 2, result.FailedCount)
	require.Equal(t, []int64{1}, repo.mutations)
	require.True(t, result.Results[0].Success)
	for _, item := range result.Results[1:] {
		require.False(t, item.Success)
		require.Equal(t, context.Canceled.Error(), item.Error)
	}
}

type failingBulkActionSubscriptionRepo struct {
	*bulkActionSubscriptionRepo
	err error
}

func (r failingBulkActionSubscriptionRepo) Delete(context.Context, int64) error {
	return r.err
}

func TestSubscriptionBulkAction_DoesNotExposeInternalErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "internal failure", err: errors.New("postgres: internal connection details"), want: "internal error"},
		{name: "wrapped cancellation", err: fmt.Errorf("postgres: internal connection details: %w", context.Canceled), want: context.Canceled.Error()},
		{name: "wrapped deadline", err: fmt.Errorf("postgres: internal connection details: %w", context.DeadlineExceeded), want: context.DeadlineExceeded.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := failingBulkActionSubscriptionRepo{
				bulkActionSubscriptionRepo: &bulkActionSubscriptionRepo{subscriptions: map[int64]*UserSubscription{1: {ID: 1}}},
				err:                        tc.err,
			}
			svc := NewSubscriptionService(nil, repo, nil, nil, nil)
			t.Cleanup(svc.Stop)
			result, err := svc.BulkSubscriptionAction(context.Background(), &BulkSubscriptionActionInput{SubscriptionIDs: []int64{1}, Action: "revoke"})
			require.NoError(t, err)
			require.Equal(t, 1, result.FailedCount)
			require.Equal(t, tc.want, result.Results[0].Error)
		})
	}
}

type transactionalBulkSubscriptionRepo struct {
	UserSubscriptionRepository
	committed       UserSubscription
	pending         map[*dbent.Tx]*UserSubscription
	reads           map[*dbent.Tx]int
	postReadFailure bool
	statusFailure   bool
}

func (r *transactionalBulkSubscriptionRepo) GetByID(ctx context.Context, _ int64) (*UserSubscription, error) {
	tx := dbent.TxFromContext(ctx)
	if tx == nil {
		return nil, errors.New("bulk mutation must use a transaction")
	}
	if r.pending[tx] == nil {
		cp := r.committed
		r.pending[tx] = &cp
		tx.OnCommit(func(next dbent.Committer) dbent.Committer {
			return dbent.CommitFunc(func(ctx context.Context, tx *dbent.Tx) error {
				if err := next.Commit(ctx, tx); err != nil {
					return err
				}
				r.committed = *r.pending[tx]
				return nil
			})
		})
	}
	r.reads[tx]++
	if r.reads[tx] > 1 && r.postReadFailure {
		return nil, errors.New("refresh failed after write")
	}
	cp := *r.pending[tx]
	return &cp, nil
}

func (r *transactionalBulkSubscriptionRepo) GetByIDForUpdate(ctx context.Context, id int64) (*UserSubscription, error) {
	return r.GetByID(ctx, id)
}

func (r *transactionalBulkSubscriptionRepo) ExtendExpiry(ctx context.Context, _ int64, expiry time.Time) error {
	r.pending[dbent.TxFromContext(ctx)].ExpiresAt = expiry
	return nil
}

func (r *transactionalBulkSubscriptionRepo) UpdateStatus(ctx context.Context, _ int64, status string) error {
	if r.statusFailure {
		return errors.New("status update failed after expiry write")
	}
	r.pending[dbent.TxFromContext(ctx)].Status = status
	return nil
}

func (r *transactionalBulkSubscriptionRepo) ResetDailyUsage(ctx context.Context, _ int64, _ *time.Time, start time.Time) error {
	sub := r.pending[dbent.TxFromContext(ctx)]
	sub.DailyUsageUSD = 0
	sub.DailyWindowStart = &start
	return nil
}

func (r *transactionalBulkSubscriptionRepo) ResetUsageWindows(ctx context.Context, _ int64, resetDaily, resetWeekly, resetMonthly bool, dailyStart, rollingStart time.Time) error {
	sub := r.pending[dbent.TxFromContext(ctx)]
	if resetDaily {
		sub.DailyUsageUSD = 0
		t := dailyStart
		sub.DailyWindowStart = &t
	}
	if resetWeekly {
		sub.WeeklyUsageUSD = 0
		t := rollingStart
		sub.WeeklyWindowStart = &t
	}
	if resetMonthly {
		sub.MonthlyUsageUSD = 0
		t := rollingStart
		sub.MonthlyWindowStart = &t
	}
	return nil
}

func TestSubscriptionBulkAction_RollsBackPostWriteFailureBeforeRetry(t *testing.T) {
	for _, tc := range []struct {
		name            string
		action          string
		postReadFailure bool
		statusFailure   bool
	}{
		{name: "extend refresh failure", action: "extend", postReadFailure: true},
		{name: "extend status failure", action: "extend", statusFailure: true},
		{name: "quota refresh failure", action: "reset_quota", postReadFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sqlDB, mock, err := sqlmock.New()
			require.NoError(t, err)
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, sqlDB)))
			t.Cleanup(func() { _ = client.Close() })
			expiresAt := time.Now().AddDate(0, 0, 30)
			status := SubscriptionStatusActive
			if tc.statusFailure {
				status = SubscriptionStatusExpired
			}
			repo := &transactionalBulkSubscriptionRepo{
				committed:       UserSubscription{ID: 1, UserID: 10, GroupID: 20, Status: status, ExpiresAt: expiresAt, DailyUsageUSD: 7},
				pending:         make(map[*dbent.Tx]*UserSubscription),
				reads:           make(map[*dbent.Tx]int),
				postReadFailure: tc.postReadFailure,
				statusFailure:   tc.statusFailure,
			}
			svc := NewSubscriptionService(nil, repo, nil, client, nil)
			t.Cleanup(svc.Stop)
			input := &BulkSubscriptionActionInput{SubscriptionIDs: []int64{1}, Action: tc.action, Days: 7, Daily: true}

			mock.ExpectBegin()
			mock.ExpectRollback()
			result, err := svc.BulkSubscriptionAction(context.Background(), input)
			require.NoError(t, err)
			require.Equal(t, 1, result.FailedCount)
			require.Equal(t, expiresAt, repo.committed.ExpiresAt)
			require.Equal(t, status, repo.committed.Status)
			require.Equal(t, float64(7), repo.committed.DailyUsageUSD)

			repo.postReadFailure, repo.statusFailure = false, false
			mock.ExpectBegin()
			mock.ExpectCommit()
			result, err = svc.BulkSubscriptionAction(context.Background(), input)
			require.NoError(t, err)
			require.Equal(t, 1, result.SuccessCount)
			if tc.action == "extend" {
				if tc.statusFailure {
					require.WithinDuration(t, time.Now().AddDate(0, 0, 7), repo.committed.ExpiresAt, 5*time.Second)
				} else {
					require.Equal(t, expiresAt.AddDate(0, 0, 7), repo.committed.ExpiresAt)
				}
				require.Equal(t, SubscriptionStatusActive, repo.committed.Status)
			} else {
				require.Zero(t, repo.committed.DailyUsageUSD)
			}
			require.NoError(t, mock.ExpectationsWereMet())
		})
	}
}

type detachedIdempotencyRepo struct {
	*inMemoryIdempotencyRepo
	renewals       atomic.Int32
	savedWithBound bool
}

func (r *detachedIdempotencyRepo) MarkSucceeded(ctx context.Context, id int64, status int, body string, expiresAt time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline, bounded := ctx.Deadline()
	r.savedWithBound = bounded && time.Until(deadline) <= 5*time.Second
	return r.inMemoryIdempotencyRepo.MarkSucceeded(ctx, id, status, body, expiresAt)
}

func (r *detachedIdempotencyRepo) ExtendProcessingLock(ctx context.Context, id int64, fingerprint string, lockedUntil, expiresAt time.Time) (bool, error) {
	ok, err := r.inMemoryIdempotencyRepo.ExtendProcessingLock(ctx, id, fingerprint, lockedUntil, expiresAt)
	if ok && err == nil {
		r.renewals.Add(1)
	}
	return ok, err
}

func TestSubscriptionBulkAction_IdempotencyDetachedExecutionPersistsAndRenewsLease(t *testing.T) {
	t.Run("client cancellation and execution deadline persist replay", func(t *testing.T) {
		for _, deadlineExpires := range []bool{false, true} {
			repo := &detachedIdempotencyRepo{inMemoryIdempotencyRepo: newInMemoryIdempotencyRepo()}
			coordinator := NewIdempotencyCoordinator(repo, DefaultIdempotencyConfig())
			requestCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			opts := IdempotencyExecuteOptions{
				Scope: "admin.subscriptions.bulk-action", Method: "POST", Route: "/api/v1/admin/subscriptions/bulk-action",
				IdempotencyKey: "cancel-test", RequireKey: true,
				Payload: map[string]int{"days": 7}, ExecutionTimeout: time.Second,
			}
			if deadlineExpires {
				opts.ExecutionTimeout = 10 * time.Millisecond
			}
			executions := 0
			execute := func(ctx context.Context) (any, error) {
				executions++
				if deadlineExpires {
					<-ctx.Done()
				} else {
					cancel()
					require.NoError(t, ctx.Err())
				}
				return map[string]int{"success_count": 1, "failed_count": 1}, nil
			}
			result, err := coordinator.Execute(requestCtx, opts, execute)
			require.NoError(t, err)
			require.NotNil(t, result.Data)
			require.True(t, repo.savedWithBound)
			replay, err := coordinator.Execute(context.Background(), opts, execute)
			require.NoError(t, err)
			require.True(t, replay.Replayed)
			require.Equal(t, 1, executions)
		}
	})

	t.Run("renews processing lease for slow batch", func(t *testing.T) {
		repo := &detachedIdempotencyRepo{inMemoryIdempotencyRepo: newInMemoryIdempotencyRepo()}
		cfg := DefaultIdempotencyConfig()
		cfg.ProcessingTimeout = 30 * time.Millisecond
		cfg.DefaultTTL = 50 * time.Millisecond
		coordinator := NewIdempotencyCoordinator(repo, cfg)
		opts := IdempotencyExecuteOptions{
			Scope: "admin.subscriptions.bulk-action", Method: "POST", Route: "/api/v1/admin/subscriptions/bulk-action",
			IdempotencyKey: "long-batch", RequireKey: true,
			Payload: map[string]int{"days": 7}, ExecutionTimeout: 2 * time.Second,
		}
		var executions atomic.Int32
		release := make(chan struct{})
		t.Cleanup(func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		execute := func(ctx context.Context) (any, error) {
			executions.Add(1)
			select {
			case <-release:
			case <-ctx.Done():
			}
			return map[string]int{"success_count": 1}, nil
		}
		completed := make(chan error, 1)
		go func() {
			_, err := coordinator.Execute(context.Background(), opts, execute)
			completed <- err
		}()
		require.Eventually(t, func() bool { return repo.renewals.Load() >= 5 }, time.Second, 5*time.Millisecond)
		_, err := coordinator.Execute(context.Background(), opts, execute)
		require.ErrorIs(t, err, ErrIdempotencyInProgress)
		require.Equal(t, int32(1), executions.Load())
		close(release)
		require.NoError(t, <-completed)
		replay, err := coordinator.Execute(context.Background(), opts, execute)
		require.NoError(t, err)
		require.True(t, replay.Replayed)
		require.Equal(t, int32(1), executions.Load())
	})
}
