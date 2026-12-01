//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestQuotaJournalRestorePreservesStreamIdentityAndReplayAC70(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pending bool
	}{
		{name: "committed_unacked_prefix_and_tail", pending: true},
		{name: "empty_acked_stream"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			client, db := isolatedSuiteDB(t)
			rdb := testRedis(t)
			cache := &billingCache{rdb: rdb}
			repo := &userPlatformQuotaRepository{client: client}
			user := mustCreateUserForQuota(t, client)
			const platform = "openai"
			mustSeedQuotaRow(t, ctx, repo, user, platform)
			row, err := repo.GetByUserPlatform(ctx, user, platform)
			require.NoError(t, err)
			at := time.Now().UTC().Truncate(time.Microsecond)
			capture := func(cost float64) {
				t.Helper()
				ok, err := cache.CaptureQuotaUsageForRow(ctx, user, platform, cost, at, time.Hour, row.RowID)
				require.NoError(t, err)
				require.True(t, ok)
			}
			read := func(n int) []service.QuotaUsageEvent {
				t.Helper()
				events, err := cache.ReadQuotaUsage(ctx, 10)
				require.NoError(t, err)
				require.Len(t, events, n)
				return events
			}
			assertUsage := func(want float64) {
				t.Helper()
				got, err := repo.GetByUserPlatform(ctx, user, platform)
				require.NoError(t, err)
				require.Equal(t, want, got.DailyUsageUSD)
				require.Equal(t, want, got.WeeklyUsageUSD)
				require.Equal(t, want, got.MonthlyUsageUSD)
			}

			capture(1.5)
			prefix := read(1)
			require.NoError(t, repo.ApplyQuotaUsage(ctx, prefix))
			var pendingSnapshot string
			if tc.pending {
				capture(0.25)
				pendingSnapshot, err = rdb.Dump(ctx, quotaJournalPendingKey).Result()
				require.NoError(t, err)
			} else {
				require.NoError(t, cache.AckQuotaUsage(ctx, prefix))
			}

			// The fixture has no concurrent writers. The SQL statement snapshots
			// the quota and cursor together, paired with the Redis key snapshots.
			_, err = db.ExecContext(ctx, `CREATE TABLE quota_checkpoint_ac70 AS
				SELECT q.id, q.daily_usage_usd, q.weekly_usage_usd, q.monthly_usage_usd, c.last_ms, c.last_seq
				FROM user_platform_quotas q CROSS JOIN user_platform_quota_journal_cursor c
				WHERE q.id = $1 AND c.singleton`, row.RowID)
			require.NoError(t, err)
			streamSnapshot, err := rdb.Dump(ctx, quotaJournalKey).Result()
			require.NoError(t, err)
			lastStreamID := func() string {
				t.Helper()
				// Redis versions can add XINFO fields. Decode only the field under test.
				info := redis.NewMapStringInterfaceCmd(ctx, "xinfo", "stream", quotaJournalKey)
				require.NoError(t, rdb.Process(ctx, info))
				id, ok := info.Val()["last-generated-id"].(string)
				require.True(t, ok)
				require.NotEmpty(t, id)
				return id
			}
			streamID := lastStreamID()
			wantLen := 0
			disturbedUsage := 3.5
			if tc.pending {
				wantLen = 2
				disturbedUsage = 3.75
			} else {
				require.Equal(t, prefix[0].ID, streamID)
			}
			before := read(wantLen)
			pendingBefore, err := rdb.HGetAll(ctx, quotaJournalPendingKey).Result()
			require.NoError(t, err)

			capture(2)
			later := read(wantLen + 1)
			require.NoError(t, repo.ApplyQuotaUsage(ctx, later))
			require.NoError(t, cache.AckQuotaUsage(ctx, later))
			assertUsage(disturbedUsage)

			tx, err := db.BeginTx(ctx, nil)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback() }()
			_, err = tx.ExecContext(ctx, `UPDATE user_platform_quotas q
				SET daily_usage_usd = b.daily_usage_usd, weekly_usage_usd = b.weekly_usage_usd,
				    monthly_usage_usd = b.monthly_usage_usd
				FROM quota_checkpoint_ac70 b WHERE q.id = b.id`)
			require.NoError(t, err)
			_, err = tx.ExecContext(ctx, `UPDATE user_platform_quota_journal_cursor c
				SET last_ms = b.last_ms, last_seq = b.last_seq FROM quota_checkpoint_ac70 b WHERE c.singleton`)
			require.NoError(t, err)
			require.NoError(t, tx.Commit())
			require.NoError(t, rdb.RestoreReplace(ctx, quotaJournalKey, 0, streamSnapshot).Err())
			if tc.pending {
				require.NoError(t, rdb.RestoreReplace(ctx, quotaJournalPendingKey, 0, pendingSnapshot).Err())
			}
			require.Equal(t, streamID, lastStreamID())
			require.Equal(t, before, read(wantLen))
			pendingAfter, err := rdb.HGetAll(ctx, quotaJournalPendingKey).Result()
			require.NoError(t, err)
			require.Equal(t, pendingBefore, pendingAfter)
			assertUsage(1.5)

			if !tc.pending {
				capture(0.25)
				wantLen = 1
			}
			events := read(wantLen)
			require.NoError(t, repo.ApplyQuotaUsage(ctx, events))
			require.NoError(t, cache.AckQuotaUsage(ctx, events))
			assertUsage(1.75)
			read(0)
			pendingCount, err := rdb.HLen(ctx, quotaJournalPendingKey).Result()
			require.NoError(t, err)
			require.Zero(t, pendingCount)
		})
	}
}
