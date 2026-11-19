package repository

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/lib/pq"
)

// ApplyQuotaUsage locks the shared cursor before the quota rows. Re-reading a
// committed stream prefix is a no-op, including when Redis ACK fails. The batch
// is folded into absolute snapshots while holding those row locks, so direct
// writes and resets never interleave with a stale read/overwrite.
func (r *userPlatformQuotaRepository) ApplyQuotaUsage(ctx context.Context, events []service.QuotaUsageEvent) error {
	if len(events) == 0 {
		return nil
	}
	for i := 1; i < len(events); i++ {
		previous, current := events[i-1], events[i]
		if !quotaIDAfter(current, previous.MS, previous.Seq) {
			return fmt.Errorf("quota journal events are not strictly ordered")
		}
	}
	return r.withTx(ctx, func(ctx context.Context, tx *dbent.Client) error {
		ms, seq, err := lockQuotaJournalCursor(ctx, tx)
		if err != nil {
			return err
		}
		var offset int
		for offset < len(events) && !quotaIDAfter(events[offset], ms, seq) {
			offset++
		}
		events := events[offset:]
		if len(events) == 0 {
			return nil
		}
		ids := make([]int64, 0, len(events))
		for _, event := range events {
			if validQuotaEvent(event) {
				ids = append(ids, event.RowID)
			}
		}
		rows, err := loadQuotaJournalRows(ctx, tx, ids)
		if err != nil {
			return err
		}
		for _, event := range events {
			if row := rows[event.RowID]; row != nil && validQuotaEvent(event) {
				row.apply(event)
			}
		}
		snapshots := make([]UserPlatformQuotaSnapshot, 0, len(rows))
		for _, row := range rows {
			if row.changed {
				snapshots = append(snapshots, row.snapshot)
			}
		}
		if err := r.BatchSnapshotUsage(ctx, snapshots, time.Now().UTC()); err != nil {
			return err
		}
		last := events[len(events)-1]
		_, err = tx.ExecContext(ctx, `UPDATE user_platform_quota_journal_cursor SET last_ms=$1,last_seq=$2 WHERE singleton`, last.MS, last.Seq)
		return err
	})
}

func quotaIDAfter(event service.QuotaUsageEvent, ms, seq int64) bool {
	return event.MS > ms || event.MS == ms && event.Seq > seq
}

func validQuotaEvent(event service.QuotaUsageEvent) bool {
	return !event.Invalid && event.RowID > 0 && !event.At.IsZero() && event.Cost > 0 && !math.IsInf(event.Cost, 0)
}

func lockQuotaJournalCursor(ctx context.Context, tx *dbent.Client) (int64, int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT last_ms,last_seq FROM user_platform_quota_journal_cursor WHERE singleton FOR UPDATE`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, 0, err
		}
		return 0, 0, fmt.Errorf("quota journal cursor row missing")
	}
	var ms, seq int64
	err = rows.Scan(&ms, &seq)
	return ms, seq, err
}

type quotaJournalRow struct {
	snapshot                              UserPlatformQuotaSnapshot
	dailyReset, weeklyReset, monthlyReset sql.NullTime
	changed                               bool
}

func loadQuotaJournalRows(ctx context.Context, tx *dbent.Client, ids []int64) (map[int64]*quotaJournalRow, error) {
	result := make(map[int64]*quotaJournalRow)
	if len(ids) == 0 {
		return result, nil
	}
	rows, err := tx.QueryContext(ctx, `
		SELECT id,user_id,platform,daily_usage_usd,weekly_usage_usd,monthly_usage_usd,
			daily_window_start,weekly_window_start,monthly_window_start,
			daily_reset_at,weekly_reset_at,monthly_reset_at
		FROM user_platform_quotas
		WHERE id=ANY($1::bigint[]) AND deleted_at IS NULL
		  AND (daily_limit_usd IS NOT NULL OR weekly_limit_usd IS NOT NULL OR monthly_limit_usd IS NOT NULL)
		ORDER BY id FOR UPDATE`, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var day, week, month sql.NullTime
		row := &quotaJournalRow{}
		s := &row.snapshot
		if err := rows.Scan(&id, &s.UserID, &s.Platform, &s.DailyUsageUSD, &s.WeeklyUsageUSD, &s.MonthlyUsageUSD,
			&day, &week, &month, &row.dailyReset, &row.weeklyReset, &row.monthlyReset); err != nil {
			return nil, err
		}
		s.DailyWindowStart, s.WeeklyWindowStart, s.MonthlyWindowStart = day.Time, week.Time, month.Time
		result[id] = row
	}
	return result, rows.Err()
}

func (r *quotaJournalRow) apply(event service.QuotaUsageEvent) {
	s := &r.snapshot
	beforeReset := func(reset sql.NullTime) bool { return reset.Valid && !event.At.After(reset.Time) }
	addCalendar := func(window time.Time, reset sql.NullTime, start *time.Time, usage *float64) {
		if beforeReset(reset) || start.After(event.At) {
			return
		}
		if start.Before(window) {
			*usage = 0
		}
		// Once post-reset usage is recorded, normalize to the calendar
		// boundary just as legacy writes do. Keep reset as a separate fence.
		*start = window
		*usage += event.Cost
		r.changed = true
	}
	addCalendar(timezone.StartOfDay(event.At), r.dailyReset, &s.DailyWindowStart, &s.DailyUsageUSD)
	addCalendar(timezone.StartOfWeek(event.At), r.weeklyReset, &s.WeeklyWindowStart, &s.WeeklyUsageUSD)
	if !beforeReset(r.monthlyReset) && !s.MonthlyWindowStart.After(event.At) {
		if s.MonthlyWindowStart.IsZero() || event.At.Sub(s.MonthlyWindowStart) >= 30*24*time.Hour {
			s.MonthlyWindowStart, s.MonthlyUsageUSD = event.At, 0
		}
		s.MonthlyUsageUSD += event.Cost
		r.changed = true
	}
}
