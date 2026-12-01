//go:build integration

package repository

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestQuotaJournalCaptureReplayResetAndRecreation(t *testing.T) {
	ctx := context.Background()
	// The integration harness starts its own Redis and migrated PostgreSQL.
	// The journal is intentionally single-instance; use that disposable Redis.
	cache := &billingCache{rdb: integrationRedis}
	repo := &userPlatformQuotaRepository{client: integrationEntClient}
	user := mustCreateUserForQuota(t, integrationEntClient)
	user2 := mustCreateUserForQuota(t, integrationEntClient)
	mustSeedQuotaRow(t, ctx, repo, user, "openai")
	mustSeedQuotaRow(t, ctx, repo, user2, "gemini")
	zero := 0.0
	seed := func(user int64, platform string, rowID int64) {
		t.Helper()
		require.NoError(t, cache.SetUserPlatformQuotaCache(ctx, user, platform, &service.UserPlatformQuotaCacheEntry{
			QuotaRowID: rowID, DailyLimitUSD: &zero, SchemaVersion: service.UserPlatformQuotaCacheSchemaV1,
			SeedOnly: true,
		}, time.Hour))
	}
	openai, err := repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	gemini, err := repo.GetByUserPlatform(ctx, user2, "gemini")
	require.NoError(t, err)
	seed(user, "openai", openai.RowID)
	seed(user2, "gemini", gemini.RowID)
	at := time.Now().UTC().Truncate(time.Microsecond)
	capture := func(user int64, platform string, amount float64, at time.Time) {
		t.Helper()
		ok, err := cache.CaptureQuotaUsage(ctx, user, platform, amount, at, time.Hour)
		require.NoError(t, err)
		require.True(t, ok)
	}
	capture(user, "openai", 1, at)
	capture(user2, "gemini", 3, at)
	capture(user, "openai", 2, at.Add(time.Millisecond))
	projection, hit, err := cache.GetUserPlatformQuotaCache(ctx, user, "openai")
	require.NoError(t, err)
	require.True(t, hit)
	require.Equal(t, 3.0, projection.DailyUsageUSD)

	// Sentinel capture does not enqueue usage even though the call is handled.
	require.NoError(t, cache.SetUserPlatformQuotaCache(ctx, user, "anthropic", &service.UserPlatformQuotaCacheEntry{
		SchemaVersion: service.UserPlatformQuotaCacheSchemaV1, SeedOnly: true,
	}, time.Hour))
	capture(user, "anthropic", 99, at)
	// One malformed event must not poison the valid entries or overwrite with 0.
	require.NoError(t, integrationRedis.XAdd(ctx, &redis.XAddArgs{Stream: quotaJournalKey, Values: map[string]any{
		"row": openai.RowID, "cost": "NaN", "at": at.UnixMicro(),
	}}).Err())
	events, err := cache.ReadQuotaUsage(ctx, 100)
	require.NoError(t, err)
	require.Len(t, events, 4)
	require.True(t, events[3].Invalid)

	// Simulate process exit between non-destructive read and DB commit.
	workerAfterCrash := &billingCache{rdb: integrationRedis}
	afterCrash, err := workerAfterCrash.ReadQuotaUsage(ctx, 100)
	require.NoError(t, err)
	require.Equal(t, events, afterCrash)
	// Reset after capture and before flush: clear only daily, not weekly/monthly.
	reset := at.Add(2 * time.Millisecond)
	require.NoError(t, repo.ResetExpiredWindow(ctx, user, "openai", "daily", reset))
	require.NoError(t, cache.DeleteUserPlatformQuotaCache(ctx, user, "openai"))
	seed(user, "openai", openai.RowID)
	_, hit, err = cache.GetUserPlatformQuotaCache(ctx, user, "openai")
	require.NoError(t, err)
	require.False(t, hit, "a stale DB projection must not be cached over pending usage")
	captured, err := cache.CaptureQuotaUsageForRow(ctx, user, "openai", 4, reset.Add(time.Millisecond), time.Hour, openai.RowID)
	require.NoError(t, err)
	require.True(t, captured)

	require.NoError(t, repo.ApplyQuotaUsage(ctx, events))
	// Simulate committed DB write with lost Redis ACK, then retry same batch.
	require.NoError(t, repo.ApplyQuotaUsage(ctx, events))
	require.NoError(t, cache.AckQuotaUsage(ctx, events))
	remaining, err := cache.ReadQuotaUsage(ctx, 100)
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	require.Equal(t, remaining[0].ID, integrationRedis.HGet(ctx, quotaJournalPendingKey, strconv.FormatInt(openai.RowID, 10)).Val())
	rec, err := repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	require.Zero(t, rec.DailyUsageUSD)
	require.Equal(t, 3.0, rec.WeeklyUsageUSD)
	require.Equal(t, 3.0, rec.MonthlyUsageUSD)
	require.NoError(t, repo.ApplyQuotaUsage(ctx, remaining))
	require.NoError(t, cache.AckQuotaUsage(ctx, remaining))
	rec, err = repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	require.Equal(t, 4.0, rec.DailyUsageUSD)
	require.True(t, rec.DailyWindowStart.Equal(timezone.StartOfDay(reset)))
	require.Equal(t, 7.0, rec.WeeklyUsageUSD)
	require.Equal(t, 7.0, rec.MonthlyUsageUSD)
	other, err := repo.GetByUserPlatform(ctx, user2, "gemini")
	require.NoError(t, err)
	require.Equal(t, 3.0, other.DailyUsageUSD)

	// A limit-only change preserves recorded and pending usage; deleting and
	// recreating a quota cannot inherit a pending event from the old row ID.
	seed(user, "openai", openai.RowID)
	capture(user, "openai", 5, reset.Add(2*time.Millisecond))
	updatedLimit := 40.0
	require.NoError(t, repo.UpsertForUser(ctx, user, []UserPlatformQuotaRecord{{Platform: "openai", DailyLimitUSD: &updatedLimit}}))
	events, err = cache.ReadQuotaUsage(ctx, 100)
	require.NoError(t, err)
	require.NoError(t, repo.ApplyQuotaUsage(ctx, events))
	require.NoError(t, cache.AckQuotaUsage(ctx, events))
	rec, err = repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	require.Equal(t, 9.0, rec.DailyUsageUSD)
	require.Equal(t, 40.0, *rec.DailyLimitUSD)
	capture(user, "openai", 6, reset.Add(3*time.Millisecond))
	require.NoError(t, repo.UpsertForUser(ctx, user, nil))
	mustSeedQuotaRow(t, ctx, repo, user, "openai")
	events, err = cache.ReadQuotaUsage(ctx, 100)
	require.NoError(t, err)
	require.NoError(t, repo.ApplyQuotaUsage(ctx, events))
	require.NoError(t, cache.AckQuotaUsage(ctx, events))
	rec, err = repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	require.NotEqual(t, openai.RowID, rec.RowID)
	require.Zero(t, rec.DailyUsageUSD)
	require.EqualValues(t, 0, integrationRedis.XLen(ctx, quotaJournalKey).Val())
}

func TestQuotaJournalReplaysAcrossConfiguredBatchBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cache := &billingCache{rdb: integrationRedis}
	repo := &userPlatformQuotaRepository{client: integrationEntClient}
	const batchSize, remainder, cost = 6000, 3, 0.125
	platforms := []string{"openai", "gemini", "grok"}
	users := make([]int64, len(platforms))
	rows := make([]int64, len(platforms))
	for i, platform := range platforms {
		users[i] = mustCreateUserForQuota(t, integrationEntClient)
		mustSeedQuotaRow(t, ctx, repo, users[i], platform)
		row, err := repo.GetByUserPlatform(ctx, users[i], platform)
		require.NoError(t, err)
		rows[i] = row.RowID
	}

	at := time.Now().UTC().Truncate(time.Microsecond)
	captureStart := time.Now()
	for i := range batchSize + remainder {
		index := i % len(platforms)
		ok, err := cache.CaptureQuotaUsageForRow(ctx, users[index], platforms[index], cost, at, time.Hour, rows[index])
		require.NoError(t, err)
		require.True(t, ok)
	}
	t.Logf("captured %d local Redis entries in %s", batchSize+remainder, time.Since(captureStart))

	for i, count := range []int{batchSize, remainder} {
		start := time.Now()
		events, err := cache.ReadQuotaUsage(ctx, batchSize)
		require.NoError(t, err)
		require.Len(t, events, count)
		require.NoError(t, repo.ApplyQuotaUsage(ctx, events))
		// Replaying a committed but unacknowledged full batch is idempotent.
		if i == 0 {
			require.NoError(t, repo.ApplyQuotaUsage(ctx, events))
		}
		require.NoError(t, cache.AckQuotaUsage(ctx, events))
		t.Logf("read, applied and acknowledged %d entries in %s (replay=%t)", count, time.Since(start), i == 0)
	}
	for i, platform := range platforms {
		row, err := repo.GetByUserPlatform(ctx, users[i], platform)
		require.NoError(t, err)
		want := float64((batchSize+remainder)/len(platforms)) * cost
		require.Equal(t, want, row.DailyUsageUSD, platform)
		require.Equal(t, want, row.WeeklyUsageUSD, platform)
		require.Equal(t, want, row.MonthlyUsageUSD, platform)
	}
	require.EqualValues(t, 0, integrationRedis.XLen(ctx, quotaJournalKey).Val())
	require.EqualValues(t, 0, integrationRedis.HLen(ctx, quotaJournalPendingKey).Val())
}

func TestQuotaJournalConcurrentReplayAndDirectPersistence(t *testing.T) {
	ctx := context.Background()
	cache := &billingCache{rdb: integrationRedis}
	repo := &userPlatformQuotaRepository{client: integrationEntClient}
	user := mustCreateUserForQuota(t, integrationEntClient)
	mustSeedQuotaRow(t, ctx, repo, user, "openai")
	rec, err := repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	at := time.Now().UTC().Truncate(time.Microsecond)
	// Initialize the windows through the original direct path.
	require.NoError(t, repo.IncrementUsageWithReset(ctx, user, "openai", 3, at))
	for i := range 10 {
		ok, err := cache.CaptureQuotaUsageForRow(ctx, user, "openai", 1, at.Add(time.Duration(i+1)*time.Microsecond), time.Hour, rec.RowID)
		require.NoError(t, err)
		require.True(t, ok)
	}
	events, err := cache.ReadQuotaUsage(ctx, 100)
	require.NoError(t, err)
	require.Len(t, events, 10)
	// Two readers can hold the same oldest prefix. The DB cursor, not an
	// in-process mutex, makes one replay a no-op. A simultaneous direct write
	// must not be overwritten by the computed snapshot.
	results := make(chan error, 3)
	go func() { results <- repo.ApplyQuotaUsage(ctx, events) }()
	go func() { results <- repo.ApplyQuotaUsage(ctx, events) }()
	go func() { results <- repo.IncrementUsageWithReset(ctx, user, "openai", 2, at.Add(20*time.Microsecond)) }()
	for range 3 {
		require.NoError(t, <-results)
	}
	require.NoError(t, cache.AckQuotaUsage(ctx, events))
	rec, err = repo.GetByUserPlatform(ctx, user, "openai")
	require.NoError(t, err)
	require.Equal(t, 15.0, rec.DailyUsageUSD)
	require.Equal(t, 15.0, rec.WeeklyUsageUSD)
	require.Equal(t, 15.0, rec.MonthlyUsageUSD)
	require.EqualValues(t, 0, integrationRedis.XLen(ctx, quotaJournalKey).Val())
	require.EqualValues(t, 0, integrationRedis.HLen(ctx, quotaJournalPendingKey).Val())
}

func TestQuotaJournalFlusherStopDrainsRealStorage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := isolatedSuiteClient(t)
	rdb := testRedis(t)
	cache := &billingCache{rdb: rdb}
	repo := &userPlatformQuotaRepository{client: client}

	platforms := []string{"openai", "gemini"}
	users := make([]int64, len(platforms))
	rowIDs := make([]int64, len(platforms))
	for i, platform := range platforms {
		users[i] = mustCreateUserForQuota(t, client)
		mustSeedQuotaRow(t, ctx, repo, users[i], platform)
		row, err := repo.GetByUserPlatform(ctx, users[i], platform)
		require.NoError(t, err)
		rowIDs[i] = row.RowID
	}
	assertUsage := func(want ...float64) {
		t.Helper()
		for i, platform := range platforms {
			row, err := repo.GetByUserPlatform(ctx, users[i], platform)
			require.NoError(t, err)
			require.Equal(t, want[i], row.DailyUsageUSD, platform)
			require.Equal(t, want[i], row.WeeklyUsageUSD, platform)
			require.Equal(t, want[i], row.MonthlyUsageUSD, platform)
		}
	}

	at := time.Now().UTC().Truncate(time.Microsecond)
	for i, cost := range []float64{0.25, 0.5, 1.25} {
		j := i % len(platforms)
		ok, err := cache.CaptureQuotaUsageForRow(ctx, users[j], platforms[j], cost, at, time.Hour, rowIDs[j])
		require.NoError(t, err)
		require.True(t, ok)
	}
	const batchSize = 2
	prefix, err := cache.ReadQuotaUsage(ctx, batchSize)
	require.NoError(t, err)
	require.Len(t, prefix, batchSize)
	// Simulate a preceding worker that committed a full batch but never ACKed.
	require.NoError(t, repo.ApplyQuotaUsage(ctx, prefix))
	assertUsage(0.25, 0.5)
	length, err := rdb.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 3, length)

	cfg := &config.Config{}
	cfg.Billing.UserPlatformQuotaFlusherEnabled = true
	cfg.Billing.UserPlatformQuotaFlushIntervalMs = int(time.Hour / time.Millisecond)
	cfg.Billing.UserPlatformQuotaFlushBatchSize = batchSize
	flusher := service.NewUserPlatformQuotaUsageFlusher(cfg, cache, NewUserPlatformQuotaServiceAdapter(repo))
	flusher.Start()
	flusher.Stop() // no periodic tick: only shutdown can drain and ACK the journal
	flusher.Stop()

	assertUsage(1.5, 0.5)
	remaining, err := cache.ReadQuotaUsage(ctx, batchSize)
	require.NoError(t, err)
	require.Empty(t, remaining)
	pending, err := rdb.HLen(ctx, quotaJournalPendingKey).Result()
	require.NoError(t, err)
	require.Zero(t, pending)
	stats := flusher.Stats()
	require.EqualValues(t, 2, stats["flush_success"])
	require.EqualValues(t, 3, stats["flush_batch_size"])
	require.Zero(t, stats["flush_error"])
}

func TestQuotaJournalMidBatchApplyFailureRetainsSuffixRealStorage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, db := isolatedSuiteDB(t)
	rdb := testRedis(t)
	cache := &billingCache{rdb: rdb}
	repo := &userPlatformQuotaRepository{client: client}

	platforms := []string{"openai", "gemini"}
	users := make([]int64, len(platforms))
	rowIDs := make([]int64, len(platforms))
	for i, platform := range platforms {
		users[i] = mustCreateUserForQuota(t, client)
		mustSeedQuotaRow(t, ctx, repo, users[i], platform)
		row, err := repo.GetByUserPlatform(ctx, users[i], platform)
		require.NoError(t, err)
		rowIDs[i] = row.RowID
	}
	assertUsage := func(want ...float64) {
		t.Helper()
		for i, platform := range platforms {
			row, err := repo.GetByUserPlatform(ctx, users[i], platform)
			require.NoError(t, err)
			require.Equal(t, want[i], row.DailyUsageUSD, platform)
			require.Equal(t, want[i], row.WeeklyUsageUSD, platform)
			require.Equal(t, want[i], row.MonthlyUsageUSD, platform)
		}
	}

	// The injected failure is a PostgreSQL error raised inside the real
	// ApplyQuotaUsage transaction. A trigger rejects gemini row updates while a
	// switch table says armed. Only the isolated database is touched.
	_, err := db.ExecContext(ctx, `CREATE TABLE quota_journal_fail_switch (armed boolean NOT NULL)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `INSERT INTO quota_journal_fail_switch VALUES (false)`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE FUNCTION quota_journal_fail_gemini() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
	IF NEW.platform = 'gemini' AND (SELECT armed FROM quota_journal_fail_switch) THEN
		RAISE EXCEPTION 'injected quota apply failure';
	END IF;
	RETURN NEW;
END
$$`)
	require.NoError(t, err)
	_, err = db.ExecContext(ctx, `CREATE TRIGGER quota_journal_fail_gemini BEFORE UPDATE ON user_platform_quotas FOR EACH ROW EXECUTE FUNCTION quota_journal_fail_gemini()`)
	require.NoError(t, err)
	setSwitch := func(armed bool) {
		t.Helper()
		_, err := db.ExecContext(ctx, `UPDATE quota_journal_fail_switch SET armed=$1`, armed)
		require.NoError(t, err)
	}

	at := time.Now().UTC().Truncate(time.Microsecond)
	for i, cost := range []float64{0.25, 0.5, 1.25, 2.0} {
		j := i % len(platforms)
		ok, err := cache.CaptureQuotaUsageForRow(ctx, users[j], platforms[j], cost, at, time.Hour, rowIDs[j])
		require.NoError(t, err)
		require.True(t, ok)
	}
	const batchSize = 2
	// The first batch commits and is ACKed while the switch is off.
	first, err := cache.ReadQuotaUsage(ctx, batchSize)
	require.NoError(t, err)
	require.Len(t, first, batchSize)
	require.NoError(t, repo.ApplyQuotaUsage(ctx, first))
	require.NoError(t, cache.AckQuotaUsage(ctx, first))
	assertUsage(0.25, 0.5)

	// The second batch is read but its real DB transaction fails on the gemini
	// update. The rollback must leave both quota rows, the cursor and the stream
	// suffix exactly as they were before the attempt.
	suffix, err := cache.ReadQuotaUsage(ctx, batchSize)
	require.NoError(t, err)
	require.Len(t, suffix, batchSize)
	newFlusher := func() *service.UserPlatformQuotaUsageFlusher {
		cfg := &config.Config{}
		cfg.Billing.UserPlatformQuotaFlusherEnabled = true
		cfg.Billing.UserPlatformQuotaFlushIntervalMs = int(time.Hour / time.Millisecond)
		cfg.Billing.UserPlatformQuotaFlushBatchSize = batchSize
		return service.NewUserPlatformQuotaUsageFlusher(cfg, cache, NewUserPlatformQuotaServiceAdapter(repo))
	}
	setSwitch(true)
	failing := newFlusher()
	failing.Start()
	failing.Stop()
	setSwitch(false)
	require.EqualValues(t, 1, failing.Stats()["flush_error"])
	require.Zero(t, failing.Stats()["flush_success"])
	assertUsage(0.25, 0.5)
	retained, err := cache.ReadQuotaUsage(ctx, 10)
	require.NoError(t, err)
	require.Equal(t, suffix, retained, "unacknowledged suffix must be retained after the rolled-back transaction")
	pendingBefore, err := rdb.HGetAll(ctx, quotaJournalPendingKey).Result()
	require.NoError(t, err)
	require.NotEmpty(t, pendingBefore)
	length, err := rdb.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, batchSize, length)

	// A retry of the same suffix now commits, then ACK removes exactly that suffix.
	retrier := newFlusher()
	retrier.Start()
	retrier.Stop()
	require.EqualValues(t, 1, retrier.Stats()["flush_success"])
	require.EqualValues(t, 2, retrier.Stats()["flush_batch_size"])
	require.Zero(t, retrier.Stats()["flush_error"])
	assertUsage(1.5, 2.5)
	remaining, err := cache.ReadQuotaUsage(ctx, batchSize)
	require.NoError(t, err)
	require.Empty(t, remaining)
	pending, err := rdb.HLen(ctx, quotaJournalPendingKey).Result()
	require.NoError(t, err)
	require.Zero(t, pending)
	length, err = rdb.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	require.Zero(t, length)
}
