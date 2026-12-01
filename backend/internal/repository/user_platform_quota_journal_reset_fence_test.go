package repository

import (
	"database/sql"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestQuotaJournalRowApplyFencePerWindow(t *testing.T) {
	// Use midday in the configured zone to keep all events in the same day.
	fenceAt := time.Date(2026, 11, 18, 12, 0, 0, 0, timezone.Location())
	windows := []struct {
		name string
		set  func(*quotaJournalRow, sql.NullTime)
	}{
		{"daily", func(r *quotaJournalRow, fence sql.NullTime) { r.dailyReset = fence }},
		{"weekly", func(r *quotaJournalRow, fence sql.NullTime) { r.weeklyReset = fence }},
		{"monthly", func(r *quotaJournalRow, fence sql.NullTime) { r.monthlyReset = fence }},
		{"unfenced", func(*quotaJournalRow, sql.NullTime) {}},
	}
	positions := []struct {
		name   string
		offset time.Duration
	}{
		{"before", -time.Millisecond}, {"exact", 0}, {"after", time.Millisecond},
	}
	for window, tc := range windows {
		for _, pos := range positions {
			t.Run(tc.name+"/"+pos.name, func(t *testing.T) {
				row := quotaJournalRow{snapshot: UserPlatformQuotaSnapshot{
					DailyWindowStart:   timezone.StartOfDay(fenceAt),
					WeeklyWindowStart:  timezone.StartOfWeek(fenceAt),
					MonthlyWindowStart: fenceAt.Add(-time.Hour),
					DailyUsageUSD:      1,
					WeeklyUsageUSD:     2,
					MonthlyUsageUSD:    3,
				}}
				tc.set(&row, sql.NullTime{Time: fenceAt, Valid: true})
				row.apply(service.QuotaUsageEvent{ID: "1-0", MS: 1, RowID: 7, At: fenceAt.Add(pos.offset), Cost: 0.5})
				want := [3]float64{1.5, 2.5, 3.5}
				// At or before the fence only its own window is protected. A
				// sibling still receives usage, regardless of which was reset.
				if window < len(want) && pos.offset <= 0 {
					want[window] -= 0.5
				}
				s := row.snapshot
				require.Equal(t, want, [3]float64{s.DailyUsageUSD, s.WeeklyUsageUSD, s.MonthlyUsageUSD})
				require.True(t, row.changed)
			})
		}
	}
}
