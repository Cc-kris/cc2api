//go:build integration

package repository

import (
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

func TestGroupUsageRollupAC213NonShanghaiHost(t *testing.T) {
	// TestMain sets time.Local before starting any workers. Do not mutate this
	// process-wide pointer while SQL/Redis goroutines are running under -race.
	require.Equal(t, "UTC", time.Local.String())
	const zone = "Asia/Shanghai"
	shanghai, err := time.LoadLocation(zone)
	require.NoError(t, err)
	ctx := t.Context()
	client, db := isolatedSuiteDB(t)
	// Pin the session used by Refresh's own RecalculateBucket transactions.
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `SET TIME ZONE 'Asia/Shanghai'`)
	require.NoError(t, err)
	group := mustCreateGroup(t, client, &service.Group{Name: "ac213", RateMultiplier: 1})
	user := mustCreateUser(t, client, &service.User{})
	key := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID})
	account := mustCreateAccount(t, client, &service.Account{Name: "ac213"})
	tx, err := db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `SET LOCAL TIME ZONE 'Asia/Shanghai'`)
	require.NoError(t, err)
	// Explicit UTC instants, independent of both session and host. Yesterday
	// contains 2+4+8+16 cents, today 32+64+128, and the earlier day 1.
	_, err = tx.ExecContext(ctx, `INSERT INTO usage_logs
		(user_id,api_key_id,account_id,group_id,model,created_at,actual_cost,total_cost)
		SELECT $1,$2,$3,$4,'ac213',stamp,cents/100.0,cents/50.0 FROM (VALUES
		('2026-05-03 15:59:59.999999+00'::timestamptz,1),
		('2026-05-03 16:00:00+00',2),
		('2026-05-03 23:59:59.999999+00',4),
		('2026-05-04 00:00:00+00',8),
		('2026-05-04 15:59:59.999999+00',16),
		('2026-05-04 16:00:00+00',32),
		('2026-05-04 16:00:00.000001+00',64),
		('2026-05-04 16:30:00+00',128)) AS entries(stamp,cents)`, user.ID, key.ID, account.ID, group.ID)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	today := time.Date(2026, 5, 5, 0, 0, 0, 0, shanghai)
	window := usagestats.GroupUsageSummaryWindow{
		TodayStart: today, YesterdayStart: today.AddDate(0, 0, -1),
		SnapshotNow: today.Add(time.Hour), // May 5 in Shanghai, still May 4 on the host.
		WeekStart:   today.AddDate(0, 0, -1), MonthStart: today.AddDate(0, 0, -4),
	}
	rollup := NewGroupUsageRollupRepository(db)
	raw := newUsageLogRepositoryWithSQL(client, db)
	find := func(rows []usagestats.GroupUsageSummary) usagestats.GroupUsageSummary {
		t.Helper()
		for _, row := range rows {
			if row.GroupID == group.ID {
				return row
			}
		}
		t.Fatal("missing group summary")
		return usagestats.GroupUsageSummary{}
	}
	check := func(clock *time.Location, yesterday, total float64) {
		t.Helper()
		require.NoError(t, rollup.Refresh(ctx, zone, window.SnapshotNow.In(clock)))
		rows, err := raw.GetAllGroupUsageSummary(ctx, window)
		require.NoError(t, err)
		want := find(rows)
		require.NotNil(t, want.YesterdayCost)
		require.Equal(t, yesterday, *want.YesterdayCost)
		require.Equal(t, 2.24, want.TodayCost)
		require.Equal(t, total, want.TotalCost)
		// The rollup reader selects one calendar bucket per call.
		for start, cost := range map[time.Time]float64{window.YesterdayStart: *want.YesterdayCost, window.TodayStart: want.TodayCost} {
			buckets, err := rollup.GetGroupUsageSummary(ctx, start)
			require.NoError(t, err)
			got := find(buckets)
			require.Equal(t, "rollup", got.GroupUsageSource)
			require.Equal(t, cost, got.TodayCost, "bucket %s", start)
			require.Equal(t, want.TotalCost, got.TotalCost)
		}
	}
	check(time.Local, 0.30, 2.55)
	// A late yesterday entry must reach the historical bucket via the trigger,
	// and must not be counted twice on the next incremental refresh.
	_, err = db.ExecContext(ctx, `INSERT INTO usage_logs
		(user_id,api_key_id,account_id,group_id,model,created_at,actual_cost,total_cost)
		VALUES ($1,$2,$3,$4,'ac213','2026-05-04 15:59:59+00',0.07,0.14)`, user.ID, key.ID, account.ID, group.ID)
	require.NoError(t, err)
	check(time.Local, 0.37, 2.62)
	check(shanghai, 0.37, 2.62)
}
