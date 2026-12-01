//go:build integration

package repository

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// A user delete cascades user_platform_quotas (FK ON DELETE CASCADE, migration
// 142). A pending journal event for the deleted row must be skipped by
// ApplyQuotaUsage while a surviving row in the same batch is still applied. The
// batch must then commit the DB cursor past both events, and the Redis ACK must
// clear the stream entries and both pending markers.
func TestQuotaJournalEventForDeletedUserRowIsSkipped(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, sqlDB := isolatedSuiteDB(t)
	rdb := testRedis(t)
	cache := &billingCache{rdb: rdb}
	repo := &userPlatformQuotaRepository{client: client}

	deleted := mustCreateUserForQuota(t, client)
	survivor := mustCreateUserForQuota(t, client)
	mustSeedQuotaRow(t, ctx, repo, deleted, "openai")
	mustSeedQuotaRow(t, ctx, repo, survivor, "gemini")
	deletedRec, err := repo.GetByUserPlatform(ctx, deleted, "openai")
	require.NoError(t, err)
	require.NotNil(t, deletedRec)
	survivorRec, err := repo.GetByUserPlatform(ctx, survivor, "gemini")
	require.NoError(t, err)
	require.NotNil(t, survivorRec)

	at := time.Now().UTC().Truncate(time.Microsecond)
	ok, err := cache.CaptureQuotaUsageForRow(ctx, deleted, "openai", 1, at, time.Hour, deletedRec.RowID)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = cache.CaptureQuotaUsageForRow(ctx, survivor, "gemini", 3, at.Add(time.Millisecond), time.Hour, survivorRec.RowID)
	require.NoError(t, err)
	require.True(t, ok)

	events, err := cache.ReadQuotaUsage(ctx, 100)
	require.NoError(t, err)
	require.Len(t, events, 2)
	require.Equal(t, deletedRec.RowID, events[0].RowID)
	require.Equal(t, survivorRec.RowID, events[1].RowID)

	// userRepository.Delete only soft-deletes (SoftDeleteMixin), so it never
	// fires the FK cascade. A hard DELETE on users exercises the cascade itself.
	res, err := sqlDB.ExecContext(ctx, `DELETE FROM users WHERE id=$1`, deleted)
	require.NoError(t, err)
	affected, err := res.RowsAffected()
	require.NoError(t, err)
	require.EqualValues(t, 1, affected)
	var remainingRows int
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT count(*) FROM user_platform_quotas WHERE id=$1`, deletedRec.RowID).Scan(&remainingRows))
	require.Zero(t, remainingRows, "quota row must be removed by the FK cascade")

	// Missing-row semantics: GetByUserPlatform maps ent NotFound to (nil, nil).
	gone, err := repo.GetByUserPlatform(ctx, deleted, "openai")
	require.NoError(t, err)
	require.Nil(t, gone)

	require.NoError(t, repo.ApplyQuotaUsage(ctx, events), "a deleted row must not fail the batch")

	survivorAfter, err := repo.GetByUserPlatform(ctx, survivor, "gemini")
	require.NoError(t, err)
	require.NotNil(t, survivorAfter)
	require.Equal(t, 3.0, survivorAfter.DailyUsageUSD)
	require.Equal(t, 3.0, survivorAfter.WeeklyUsageUSD)
	require.Equal(t, 3.0, survivorAfter.MonthlyUsageUSD)

	var lastMS, lastSeq int64
	require.NoError(t, sqlDB.QueryRowContext(ctx,
		`SELECT last_ms,last_seq FROM user_platform_quota_journal_cursor WHERE singleton`).Scan(&lastMS, &lastSeq))
	require.Equal(t, events[1].MS, lastMS)
	require.Equal(t, events[1].Seq, lastSeq)

	require.NoError(t, cache.AckQuotaUsage(ctx, events))
	streamLen, err := rdb.XLen(ctx, quotaJournalKey).Result()
	require.NoError(t, err)
	require.Zero(t, streamLen)
	pendingLen, err := rdb.HLen(ctx, quotaJournalPendingKey).Result()
	require.NoError(t, err)
	require.Zero(t, pendingLen)
	for _, rowID := range []int64{deletedRec.RowID, survivorRec.RowID} {
		_, err := rdb.HGet(ctx, quotaJournalPendingKey, strconv.FormatInt(rowID, 10)).Result()
		require.ErrorIs(t, err, redis.Nil, "pending marker for row %d must be cleared", rowID)
	}
}
