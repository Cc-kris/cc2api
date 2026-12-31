package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

type recordingSchedulerCacheStub struct {
	service.SchedulerCache
	mu      sync.Mutex
	latest  *service.Account
	writes  int
	onWrite func(*service.Account)
}

func (c *recordingSchedulerCacheStub) SetAccount(_ context.Context, account *service.Account) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes++
	if account != nil {
		cloned := *account
		c.latest = &cloned
	}
	if c.onWrite != nil {
		c.onWrite(account)
	}
	return nil
}

func TestAccountRepo_SetRateLimitedIfLater_MonotonicSQL(t *testing.T) {
	t.Run("extends when current reset is null or earlier and syncs scheduler snapshot", func(t *testing.T) {
		db, mock, matcher := newRecordingSQLMock(t)
		driver := entsql.OpenDB(dialect.Postgres, db)
		client := dbent.NewClient(dbent.Driver(driver))
		t.Cleanup(func() { _ = client.Close() })

		id := int64(81)
		resetAt := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)

		mock.ExpectExec(`WITH updated AS`).
			WithArgs(id, resetAt, service.SchedulerOutboxEventAccountChanged).
			WillReturnResult(sqlmock.NewResult(0, 1))
		// syncSchedulerAccountSnapshotDetached reads the updated row via GetByID.
		mock.ExpectQuery(`SELECT .* FROM "accounts"`).
			WillReturnError(sql.ErrNoRows)

		repo := newAccountRepositoryWithSQL(client, db, &noopSchedulerCacheStub{})
		require.NoError(t, repo.SetRateLimitedIfLater(context.Background(), id, resetAt))
		require.NoError(t, mock.ExpectationsWereMet())
		require.NotEmpty(t, matcher.queries)

		query := matcher.queries[0]
		require.Contains(t, query, "UPDATE accounts SET rate_limited_at = now(), rate_limit_reset_at = $2")
		require.Contains(t, query, "rate_limit_reset_at IS NULL OR rate_limit_reset_at < $2")
		require.Contains(t, query, "INSERT INTO scheduler_outbox")
	})

	t.Run("does not shorten or sync cache when DB already has a later reset", func(t *testing.T) {
		db, mock, matcher := newRecordingSQLMock(t)
		id := int64(82)
		shorterReset := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)

		mock.ExpectExec(`WITH updated AS`).
			WithArgs(id, shorterReset, service.SchedulerOutboxEventAccountChanged).
			WillReturnResult(sqlmock.NewResult(0, 0))

		cache := &recordingSchedulerCacheStub{}
		repo := newAccountRepositoryWithSQL(nil, db, cache)
		require.NoError(t, repo.SetRateLimitedIfLater(context.Background(), id, shorterReset))
		require.NoError(t, mock.ExpectationsWereMet())
		require.Len(t, matcher.queries, 1, "no-op conditional update must not query DB or sync cache")
		require.Zero(t, cache.writes)
	})
}

func TestAccountRepo_SyncSchedulerSnapshot_ConcurrentPreservesXY(t *testing.T) {
	// Verify per-account snapshotSyncLocks serializes GetByID -> SetAccount
	// so concurrent model cooldown syncs never interleave an older snapshot over a newer one.
	db, mock, _ := newRecordingSQLMock(t)
	mock.MatchExpectationsInOrder(false)
	driver := entsql.OpenDB(dialect.Postgres, db)
	client := dbent.NewClient(dbent.Driver(driver))
	t.Cleanup(func() { _ = client.Close() })

	var stateMu sync.Mutex
	modelLimits := map[string]any{}
	now := time.Now().UTC().Truncate(time.Second)

	makeRow := func(limits map[string]any) *sqlmock.Rows {
		extraBytes, err := json.Marshal(map[string]any{"model_rate_limits": limits})
		require.NoError(t, err)
		return sqlmock.NewRows([]string{
			"id", "created_at", "updated_at", "deleted_at",
			"name", "notes", "platform", "type", "credentials", "extra",
			"proxy_id", "concurrency", "priority", "rate_multiplier", "upstream_cost_multiplier",
			"status", "error_message", "last_used_at", "expires_at", "auto_pause_on_expired",
			"schedulable", "rate_limited_at", "rate_limit_reset_at", "overload_until",
			"temp_unschedulable_until", "temp_unschedulable_reason",
			"session_window_start", "session_window_end", "session_window_status",
			"parent_account_id", "quota_dimension", "load_factor",
		}).AddRow(
			int64(901), now, now, nil,
			"ag-sync", nil, service.PlatformAntigravity, service.AccountTypeOAuth, []byte(`{}`), extraBytes,
			nil, 1, 1, 1.0, nil,
			service.StatusActive, "", nil, nil, false,
			true, nil, nil, nil,
			nil, "",
			nil, nil, "",
			nil, "", nil,
		)
	}

	// Simulate DB commit order: X commits first, then Y commits so final DB state has both X and Y.
	stateMu.Lock()
	modelLimits["claude-sonnet-4-5"] = map[string]any{"rate_limit_reset_at": now.Add(10 * time.Minute).Format(time.RFC3339)}
	firstSnapshot := maps.Clone(modelLimits)
	modelLimits["gemini-3.1-flash-image"] = map[string]any{"rate_limit_reset_at": now.Add(10 * time.Minute).Format(time.RFC3339)}
	finalSnapshot := maps.Clone(modelLimits)
	stateMu.Unlock()

	mock.ExpectQuery(`SELECT .* FROM "accounts"`).WillReturnRows(makeRow(firstSnapshot))
	mock.ExpectQuery(`SELECT .* FROM "account_groups"`).WillReturnRows(sqlmock.NewRows([]string{"account_id", "group_id", "priority", "created_at"}))
	mock.ExpectQuery(`SELECT .* FROM "accounts"`).WillReturnRows(makeRow(finalSnapshot))
	mock.ExpectQuery(`SELECT .* FROM "account_groups"`).WillReturnRows(sqlmock.NewRows([]string{"account_id", "group_id", "priority", "created_at"}))

	cache := &recordingSchedulerCacheStub{}
	repo := newAccountRepositoryWithSQL(client, db, cache)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		repo.syncSchedulerAccountSnapshot(context.Background(), 901)
	}()
	go func() {
		defer wg.Done()
		repo.syncSchedulerAccountSnapshot(context.Background(), 901)
	}()
	wg.Wait()

	require.NoError(t, mock.ExpectationsWereMet())
	require.Equal(t, 2, cache.writes)
	require.NotNil(t, cache.latest)
	limits, ok := cache.latest.Extra["model_rate_limits"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, limits, "claude-sonnet-4-5")
	require.Contains(t, limits, "gemini-3.1-flash-image")
}
