package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// fakeLeaderLockCache is an in-memory LeaderLockCache for unit tests. It models the
// compare-and-delete release semantics of the real Redis-backed implementation.
type fakeLeaderLockCache struct {
	mu                  sync.Mutex
	owners              map[string]string
	acquireErr          error
	lastAcquireTTL      time.Duration
	lastReleaseHasDeadl bool
	lastReleaseCtxErr   error
	releaseCalls        int
}

func (f *fakeLeaderLockCache) TryAcquireLeaderLock(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	if f.acquireErr != nil {
		return false, f.acquireErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastAcquireTTL = ttl
	if f.owners == nil {
		f.owners = map[string]string{}
	}
	if _, held := f.owners[key]; held {
		return false, nil
	}
	f.owners[key] = owner
	return true, nil
}

func (f *fakeLeaderLockCache) ReleaseLeaderLock(ctx context.Context, key, owner string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releaseCalls++
	_, f.lastReleaseHasDeadl = ctx.Deadline()
	f.lastReleaseCtxErr = ctx.Err()
	if f.owners[key] == owner {
		delete(f.owners, key)
	}
	return nil
}

func (f *fakeLeaderLockCache) forceOwner(key, owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners == nil {
		f.owners = map[string]string{}
	}
	f.owners[key] = owner
}

func (f *fakeLeaderLockCache) heldBy(key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owners[key]
}

func TestTryAcquireSingletonLeaderLock_NoBackendRunsUngated(t *testing.T) {
	release, ok := tryAcquireSingletonLeaderLock(context.Background(), nil, nil, "k", "inst", time.Minute)
	require.True(t, ok)
	require.NotNil(t, release)
	require.NotPanics(t, release)
}

func TestTryAcquireSingletonLeaderLock_ContendedThenReleased(t *testing.T) {
	cache := &fakeLeaderLockCache{}
	ctx := context.Background()
	const key = "leader:test:contended"

	releaseA, ok := tryAcquireSingletonLeaderLock(ctx, cache, nil, key, "A", time.Minute)
	require.True(t, ok, "first instance should acquire")
	require.Equal(t, "A", cache.heldBy(key))

	_, okB := tryAcquireSingletonLeaderLock(ctx, cache, nil, key, "B", time.Minute)
	require.False(t, okB, "peer must be locked out while the lock is held")

	releaseA()
	require.Empty(t, cache.heldBy(key), "release must free the lock")

	releaseB, okB := tryAcquireSingletonLeaderLock(ctx, cache, nil, key, "B", time.Minute)
	require.True(t, okB, "peer should acquire after the holder releases")
	releaseB()
}

func TestTryAcquireSingletonLeaderLock_ReleaseUsesIndependentTimeoutAfterParentCancel(t *testing.T) {
	cache := &fakeLeaderLockCache{}
	ctx, cancel := context.WithCancel(context.Background())

	release, ok := tryAcquireSingletonLeaderLock(ctx, cache, nil, "leader:test:timeout", "A", 5*time.Minute)
	require.True(t, ok)
	require.Equal(t, 5*time.Minute, cache.lastAcquireTTL)

	// Cancel caller context before releasing; release must still use an independent 2s context.
	cancel()
	release()

	require.Equal(t, 1, cache.releaseCalls)
	require.True(t, cache.lastReleaseHasDeadl, "release must set an independent timeout")
	require.NoError(t, cache.lastReleaseCtxErr, "release context must not inherit canceled caller context")
	require.Empty(t, cache.heldBy("leader:test:timeout"))
}

func TestTryAcquireSingletonLeaderLock_ExpiredTakeoverStaleReleaseDoesNotDeleteNewOwner(t *testing.T) {
	cache := &fakeLeaderLockCache{}
	const key = "leader:test:takeover"

	releaseA, ok := tryAcquireSingletonLeaderLock(context.Background(), cache, nil, key, "A", time.Minute)
	require.True(t, ok)

	// Simulate TTL expiry and peer B taking ownership.
	cache.forceOwner(key, "B")

	// A's late release must not remove B's ownership.
	releaseA()
	require.Equal(t, "B", cache.heldBy(key))
}

// When the cache errors, the helper must fall through rather than acquire via the
// cache. With no DB configured it runs ungated so the job is never starved by a
// flaky Redis.
func TestTryAcquireSingletonLeaderLock_CacheErrorFallsThroughNoDB(t *testing.T) {
	cache := &fakeLeaderLockCache{acquireErr: context.DeadlineExceeded}
	release, ok := tryAcquireSingletonLeaderLock(context.Background(), cache, nil, "k", "inst", time.Minute)
	require.True(t, ok, "cache error with no DB must run ungated, not skip")
	require.NotNil(t, release)
	require.NotPanics(t, release)
}

func TestTryAcquireSingletonLeaderLock_CacheErrorFallsBackToPGAdvisoryLock(t *testing.T) {
	const key = "leader:test:pg-fallback"
	lockID := hashAdvisoryLockID(key)

	t.Run("acquired_and_unlocked", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectQuery(`SELECT pg_try_advisory_lock\(\$1\)`).
			WithArgs(lockID).
			WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(true))
		mock.ExpectExec(`SELECT pg_advisory_unlock\(\$1\)`).
			WithArgs(lockID).
			WillReturnResult(sqlmock.NewResult(0, 1))

		cache := &fakeLeaderLockCache{acquireErr: errors.New("redis down")}
		release, ok := tryAcquireSingletonLeaderLock(context.Background(), cache, db, key, "A", time.Minute)
		require.True(t, ok)
		require.NotNil(t, release)

		release()
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("contended_in_pg", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		mock.ExpectQuery(`SELECT pg_try_advisory_lock\(\$1\)`).
			WithArgs(lockID).
			WillReturnRows(sqlmock.NewRows([]string{"pg_try_advisory_lock"}).AddRow(false))

		cache := &fakeLeaderLockCache{acquireErr: errors.New("redis down")}
		release, ok := tryAcquireSingletonLeaderLock(context.Background(), cache, db, key, "B", time.Minute)
		require.False(t, ok)
		require.Nil(t, release)
		require.NoError(t, mock.ExpectationsWereMet())
	})
}

func TestDashboardAggregationService_LeaderLock(t *testing.T) {
	newCfg := func() *config.Config {
		return &config.Config{
			DashboardAgg: config.DashboardAggregationConfig{
				Enabled:         true,
				IntervalSeconds: 60,
				LookbackSeconds: 120,
				Retention: config.DashboardAggregationRetentionConfig{
					UsageLogsDays: 1,
					HourlyDays:    1,
					DailyDays:     1,
				},
			},
		}
	}

	t.Run("non_leader_skips_aggregation_and_retention", func(t *testing.T) {
		cache := &fakeLeaderLockCache{}
		_, _ = cache.TryAcquireLeaderLock(context.Background(), dashboardAggregationLeaderLockKey, "peer", dashboardAggregationLeaderLockTTL)

		repo := &dashboardAggregationRepoTestStub{watermark: time.Unix(0, 0).UTC()}
		svc := NewDashboardAggregationService(repo, nil, newCfg())
		svc.SetLeaderLock(cache, nil)

		svc.runScheduledAggregation()
		svc.runScheduledRetention()

		require.Zero(t, repo.aggregateCalls, "non-leader must not run aggregation")
		require.Zero(t, repo.cleanupUsageCalls, "non-leader must not run retention cleanup")
	})

	t.Run("two_instances_only_one_runs_per_cycle", func(t *testing.T) {
		cache := &fakeLeaderLockCache{}
		started := make(chan struct{})
		unblock := make(chan struct{})
		var runs atomic.Int32

		repo := &blockingDashboardAggregationRepoStub{
			onAggregate: func() {
				if runs.Add(1) == 1 {
					close(started)
					<-unblock
				}
			},
		}

		svc1 := NewDashboardAggregationService(repo, nil, newCfg())
		svc1.SetLeaderLock(cache, nil)
		svc2 := NewDashboardAggregationService(repo, nil, newCfg())
		svc2.SetLeaderLock(cache, nil)

		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			svc1.runScheduledAggregation()
		}()

		<-started
		// While svc1 holds the leader lock, svc2 must skip.
		svc2.runScheduledAggregation()
		require.Equal(t, int32(1), runs.Load())

		close(unblock)
		wg.Wait()

		// Lock released after svc1 finishes: next cycle can run.
		require.Empty(t, cache.heldBy(dashboardAggregationLeaderLockKey))
		require.Equal(t, 5*time.Minute, cache.lastAcquireTTL)
	})

	t.Run("single_instance_runs_every_cycle", func(t *testing.T) {
		for name, cache := range map[string]LeaderLockCache{"with_cache": &fakeLeaderLockCache{}, "no_backend": nil} {
			t.Run(name, func(t *testing.T) {
				repo := &dashboardAggregationRepoTestStub{watermark: time.Now().UTC().Add(-time.Minute)}
				svc := NewDashboardAggregationService(repo, nil, newCfg())
				svc.SetLeaderLock(cache, nil)

				svc.runScheduledAggregation()
				svc.runScheduledAggregation()

				require.Equal(t, 2, repo.aggregateCalls)
			})
		}
	})
}

type blockingDashboardAggregationRepoStub struct {
	dashboardAggregationRepoTestStub
	onAggregate func()
}

func (b *blockingDashboardAggregationRepoStub) AggregateRange(ctx context.Context, start, end time.Time) error {
	if b.onAggregate != nil {
		b.onAggregate()
	}
	return b.dashboardAggregationRepoTestStub.AggregateRange(ctx, start, end)
}

func TestPaymentOrderExpiryService_LeaderLock(t *testing.T) {
	t.Run("non_leader_skips_reconcile_and_expiry", func(t *testing.T) {
		cache := &fakeLeaderLockCache{}
		_, _ = cache.TryAcquireLeaderLock(context.Background(), paymentOrderExpiryLeaderLockKey, "peer", paymentOrderExpiryLeaderLockTTL)

		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		paymentSvc := &PaymentService{entClient: client}

		svc := NewPaymentOrderExpiryService(paymentSvc, time.Minute)
		svc.SetLeaderLock(cache, nil)

		// No SQL expectations set: if runOnce called paymentSvc, sqlmock would error.
		svc.runOnce()
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("leader_runs_and_releases_with_3m_ttl", func(t *testing.T) {
		cache := &fakeLeaderLockCache{}

		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
		paymentSvc := &PaymentService{entClient: client}

		// Expect both pending wxpay reconcile query and expired orders query.
		mock.ExpectQuery(`SELECT .* FROM "payment_orders"`).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		mock.ExpectQuery(`SELECT .* FROM "payment_orders"`).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		svc := NewPaymentOrderExpiryService(paymentSvc, time.Minute)
		svc.SetLeaderLock(cache, nil)

		svc.runOnce()

		require.NoError(t, mock.ExpectationsWereMet())
		require.Equal(t, 3*time.Minute, cache.lastAcquireTTL)
		require.Empty(t, cache.heldBy(paymentOrderExpiryLeaderLockKey), "lock must be released after cycle")
	})
}

func TestSubscriptionExpiryService_ReminderSkipsScanWhenNotLeader(t *testing.T) {
	cache := &fakeLeaderLockCache{}
	// A peer already holds the reminder leader lock.
	_, _ = cache.TryAcquireLeaderLock(context.Background(), subscriptionExpiryReminderLeaderLockKey, "peer", time.Minute)

	repo := &subscriptionExpiryRepoStub{}
	settingRepo := &subscriptionExpirySettingRepoStub{values: map[string]string{SettingKeySMTPHost: "smtp.example.com"}}
	svc := NewSubscriptionExpiryService(repo, time.Minute)
	svc.SetSettingRepository(settingRepo)
	svc.SetNotificationEmailService(NewNotificationEmailService(settingRepo, NewEmailService(settingRepo, nil)))
	svc.SetLeaderLock(cache, nil)

	svc.sendExpiryReminders(context.Background())

	require.Zero(t, repo.listCalls, "non-leader must not scan active subscriptions")
}

func TestSubscriptionExpiryService_ReminderScansWhenLeader(t *testing.T) {
	cache := &fakeLeaderLockCache{}
	repo := &subscriptionExpiryRepoStub{}
	settingRepo := &subscriptionExpirySettingRepoStub{values: map[string]string{SettingKeySMTPHost: "smtp.example.com"}}
	svc := NewSubscriptionExpiryService(repo, time.Minute)
	svc.SetSettingRepository(settingRepo)
	svc.SetNotificationEmailService(NewNotificationEmailService(settingRepo, NewEmailService(settingRepo, nil)))
	svc.SetLeaderLock(cache, nil)

	svc.sendExpiryReminders(context.Background())

	require.Equal(t, 1, repo.listCalls, "leader should scan active subscriptions once")
	require.Equal(t, 5*time.Minute, cache.lastAcquireTTL)
	require.Empty(t, cache.heldBy(subscriptionExpiryReminderLeaderLockKey))
}

// Single-instance correctness: the lock is released at the end of each cycle, so
// the same instance must re-acquire it and run on every subsequent cycle (no
// self-lockout). Covers both the cache-backed path and the no-backend path.
func TestSubscriptionExpiryService_ReminderRunsEveryCycleSingleInstance(t *testing.T) {
	cases := map[string]LeaderLockCache{
		"with_cache": &fakeLeaderLockCache{},
		"no_backend": nil,
	}
	for name, cache := range cases {
		t.Run(name, func(t *testing.T) {
			repo := &subscriptionExpiryRepoStub{}
			settingRepo := &subscriptionExpirySettingRepoStub{values: map[string]string{SettingKeySMTPHost: "smtp.example.com"}}
			svc := NewSubscriptionExpiryService(repo, time.Minute)
			svc.SetSettingRepository(settingRepo)
			svc.SetNotificationEmailService(NewNotificationEmailService(settingRepo, NewEmailService(settingRepo, nil)))
			svc.SetLeaderLock(cache, nil)

			// Three consecutive cycles, mimicking the ticker loop.
			svc.sendExpiryReminders(context.Background())
			svc.sendExpiryReminders(context.Background())
			svc.sendExpiryReminders(context.Background())

			require.Equal(t, 3, repo.listCalls, "single instance must run every cycle")
		})
	}
}
