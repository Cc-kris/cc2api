package repository

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// Use the production flusher and repository adapter, with SQL transaction
// expectations and a journal that can fail one ACK without removing its prefix.
func TestQuotaJournalReplaysAcrossManagementResetAfterLostAck(t *testing.T) {
	for _, tc := range []struct {
		name      string
		resetErr  error
		wantDaily float64
	}{
		{name: "committed_reset", wantDaily: 0.5},
		{name: "failed_reset", resetErr: errors.New("reset update rejected"), wantDaily: 3.75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			require.NoError(t, err)
			client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
			t.Cleanup(func() { _ = client.Close() })
			repo := NewUserPlatformQuotaServiceAdapter(&userPlatformQuotaRepository{client: client})

			const rowID, userID int64 = 7, 42
			const platform = "openai"
			resetAt := time.Date(2026, 11, 18, 12, 0, 0, 0, timezone.Location()).UTC()
			day, week, month := timezone.StartOfDay(resetAt), timezone.StartOfWeek(resetAt), resetAt.Add(-2*time.Hour)
			before := service.QuotaUsageEvent{ID: "10-1", MS: 10, Seq: 1, RowID: rowID, Cost: 1.25, At: resetAt.Add(-time.Millisecond)}
			after := service.QuotaUsageEvent{ID: "10-2", MS: 10, Seq: 2, RowID: rowID, Cost: 0.5, At: resetAt.Add(time.Millisecond)}
			journal := &quotaResetReplayJournal{events: []service.QuotaUsageEvent{before}, loseNextAck: true, committed: mock.ExpectationsWereMet}
			cfg := &config.Config{}
			cfg.Billing.UserPlatformQuotaFlusherEnabled = true
			cfg.Billing.UserPlatformQuotaFlushIntervalMs = int(time.Hour / time.Millisecond)
			cfg.Billing.UserPlatformQuotaFlushBatchSize = 3
			flush := func() map[string]int64 {
				flusher := service.NewUserPlatformQuotaUsageFlusher(cfg, journal, repo)
				flusher.Start()
				flusher.Stop() // only the final drain runs with this interval
				return flusher.Stats()
			}
			expectApply := func(prevMS, prevSeq int64, event service.QuotaUsageEvent, daily, other float64, start time.Time, fence any, wantDaily, wantOther float64) {
				mock.ExpectBegin()
				mock.ExpectQuery(regexp.QuoteMeta(`SELECT last_ms,last_seq FROM user_platform_quota_journal_cursor WHERE singleton FOR UPDATE`)).
					WillReturnRows(sqlmock.NewRows([]string{"last_ms", "last_seq"}).AddRow(prevMS, prevSeq))
				mock.ExpectQuery(regexp.QuoteMeta(`FROM user_platform_quotas WHERE id=ANY($1::bigint[])`) + `.*ORDER BY id FOR UPDATE`).
					WithArgs("{7}").WillReturnRows(sqlmock.NewRows([]string{"id", "user_id", "platform", "daily_usage_usd", "weekly_usage_usd", "monthly_usage_usd",
					"daily_window_start", "weekly_window_start", "monthly_window_start", "daily_reset_at", "weekly_reset_at", "monthly_reset_at"}).
					AddRow(rowID, userID, platform, daily, other, other, start, week, month, fence, nil, nil))
				mock.ExpectExec(`^UPDATE user_platform_quotas AS q SET`).
					WithArgs(sqlmock.AnyArg(), userID, platform, wantDaily, wantOther, wantOther, day, week, month).
					WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectExec(regexp.QuoteMeta(`UPDATE user_platform_quota_journal_cursor SET last_ms=$1,last_seq=$2 WHERE singleton`)).
					WithArgs(event.MS, event.Seq).WillReturnResult(sqlmock.NewResult(0, 1))
				mock.ExpectCommit()
			}

			expectApply(0, 0, before, 2, 2, day, nil, 3.25, 3.25)
			first := flush()
			require.NoError(t, mock.ExpectationsWereMet())
			require.EqualValues(t, 1, first["flush_error"])
			require.Zero(t, first["flush_success"])
			require.Equal(t, [][]service.QuotaUsageEvent{{before}}, journal.acks)
			require.Equal(t, []service.QuotaUsageEvent{before}, journal.events)

			// Management reset happens after the DB cursor commits and before the
			// old journal prefix can be acknowledged. Only daily can be reset.
			reset := mock.ExpectExec(regexp.QuoteMeta(`UPDATE user_platform_quotas
				SET daily_usage_usd = 0, daily_window_start = $1, daily_reset_at = $1, updated_at = NOW()
				WHERE user_id = $2 AND platform = $3 AND deleted_at IS NULL`)).WithArgs(resetAt, userID, platform)
			daily, start, fence := 3.25, day, any(nil)
			if tc.resetErr != nil {
				reset.WillReturnError(tc.resetErr)
				require.ErrorIs(t, repo.ResetExpiredWindow(context.Background(), userID, platform, "daily", resetAt), tc.resetErr)
			} else {
				reset.WillReturnResult(sqlmock.NewResult(0, 1))
				require.NoError(t, repo.ResetExpiredWindow(context.Background(), userID, platform, "daily", resetAt))
				daily, start, fence = 0, resetAt, resetAt
			}
			require.NoError(t, mock.ExpectationsWereMet())
			journal.events = append(journal.events, after)

			// On restart only the new sequence within the same Redis timestamp
			// can modify usage. The earlier event is ACKed but not folded again.
			expectApply(before.MS, before.Seq, after, daily, 3.25, start, fence, tc.wantDaily, 3.75)
			second := flush()
			require.NoError(t, mock.ExpectationsWereMet())
			require.Zero(t, second["flush_error"])
			require.EqualValues(t, 1, second["flush_success"])
			require.EqualValues(t, 2, second["flush_batch_size"])
			require.Equal(t, [][]service.QuotaUsageEvent{{before}, {before, after}}, journal.acks)
			require.Empty(t, journal.events)
		})
	}
}

type quotaResetReplayJournal struct {
	service.BillingCache
	events      []service.QuotaUsageEvent
	acks        [][]service.QuotaUsageEvent
	loseNextAck bool
	committed   func() error
}

func (j *quotaResetReplayJournal) ReadQuotaUsage(_ context.Context, size int) ([]service.QuotaUsageEvent, error) {
	return slices.Clone(j.events[:min(size, len(j.events))]), nil
}

func (j *quotaResetReplayJournal) AckQuotaUsage(_ context.Context, events []service.QuotaUsageEvent) error {
	if err := j.committed(); err != nil {
		return fmt.Errorf("ACK before the expected database commit: %w", err)
	}
	if len(events) > len(j.events) || !slices.Equal(events, j.events[:len(events)]) {
		return fmt.Errorf("ACK is not the retained journal prefix: %v", events)
	}
	j.acks = append(j.acks, slices.Clone(events))
	if j.loseNextAck {
		j.loseNextAck = false
		return errors.New("journal ACK not delivered")
	}
	j.events = j.events[len(events):]
	return nil
}
