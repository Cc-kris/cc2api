//go:build unit

package service

import (
	"context"
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFixedQuotaWindows_CreateAndUpdate(t *testing.T) {
	// synctest starts on Saturday 2000-01-01 at 08:00 in Shanghai.
	const boundary = "1999-12-31T23:00:00Z"
	const active = "2000-01-01T07:15:00.123+08:00"
	for _, tc := range []struct {
		name, start, wantStart string
		wantUsed               float64
	}{
		{"missing", "", boundary, 0},
		{"stale", "1999-12-31T22:59:59Z", boundary, 0},
		{"on boundary", boundary, boundary, 8.25},
		{"active", active, active, 8.25},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				extra := map[string]any{
					"quota_reset_timezone": "Asia/Shanghai", "quota_used": 42.0,
					"quota_daily_limit": 10.0, "quota_daily_reset_mode": "fixed", "quota_daily_reset_hour": 7,
					"quota_weekly_limit": 50.0, "quota_weekly_reset_mode": "fixed", "quota_weekly_reset_hour": 7, "quota_weekly_reset_day": 6,
					"quota_daily_used": 8.25, "quota_weekly_used": 8.25,
				}
				if tc.start != "" {
					extra["quota_daily_start"], extra["quota_weekly_start"] = tc.start, tc.start
				}
				repo := &updateAccountOveragesRepoStub{account: &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Status: StatusActive, Extra: extra}}
				svc := &adminServiceImpl{accountRepo: repo}
				created, err := svc.CreateAccount(ctx, &CreateAccountInput{
					Name: "quota", Platform: PlatformAnthropic, Type: AccountTypeAPIKey,
					Extra: maps.Clone(extra), SkipDefaultGroupBind: true,
				})
				require.NoError(t, err)
				edit := maps.Clone(extra)
				edit["quota_daily_start"], edit["quota_weekly_start"] = active, active
				edit["quota_daily_used"], edit["quota_weekly_used"] = 1.0, 2.0
				updated, err := svc.UpdateAccount(ctx, 1, &UpdateAccountInput{Extra: edit})
				require.NoError(t, err)
				for _, account := range []*Account{created, updated} {
					require.Equal(t, tc.wantStart, account.Extra["quota_daily_start"])
					require.Equal(t, tc.wantStart, account.Extra["quota_weekly_start"])
					require.Equal(t, tc.wantUsed, account.Extra["quota_daily_used"])
					require.Equal(t, tc.wantUsed, account.Extra["quota_weekly_used"])
					require.Equal(t, "2000-01-01T23:00:00Z", account.Extra["quota_daily_reset_at"])
					require.Equal(t, "2000-01-07T23:00:00Z", account.Extra["quota_weekly_reset_at"])
					require.Equal(t, 42.0, account.Extra["quota_used"])
				}
			})
		})
	}
}

func TestFixedQuotaWindows_TimezoneBoundary(t *testing.T) {
	// Sunday midnight in Shanghai; the weekly reset follows one hour later.
	boundary := time.Date(2026, 3, 14, 16, 0, 0, 0, time.UTC)
	extra := map[string]any{
		"quota_reset_timezone": "Asia/Shanghai",
		"quota_daily_limit":    10, "quota_daily_reset_mode": "fixed",
		"quota_weekly_limit": 30, "quota_weekly_reset_mode": "fixed", "quota_weekly_reset_day": 0, "quota_weekly_reset_hour": 1,
		"quota_daily_start": "2026-03-13T18:00:00Z", "quota_daily_used": 1.0,
		"quota_weekly_start": "2026-03-13T18:00:00Z", "quota_weekly_used": 3.0,
	}
	NormalizeFixedQuotaWindows(extra, extra, boundary.Add(-time.Nanosecond))
	require.Equal(t, 1.0, extra["quota_daily_used"])
	require.Equal(t, "2026-03-14T16:00:00Z", extra["quota_daily_reset_at"])
	NormalizeFixedQuotaWindows(extra, extra, boundary)
	require.Equal(t, 0.0, extra["quota_daily_used"])
	require.Equal(t, "2026-03-14T16:00:00Z", extra["quota_daily_start"])
	require.Equal(t, "2026-03-15T16:00:00Z", extra["quota_daily_reset_at"])
	require.Equal(t, 3.0, extra["quota_weekly_used"])
	require.Equal(t, "2026-03-14T17:00:00Z", extra["quota_weekly_reset_at"])
	extra["quota_daily_used"] = 2.0
	NormalizeFixedQuotaWindows(extra, extra, boundary.Add(time.Hour))
	require.Equal(t, 2.0, extra["quota_daily_used"])
	require.Equal(t, 0.0, extra["quota_weekly_used"])
	require.Equal(t, "2026-03-14T17:00:00Z", extra["quota_weekly_start"])
	require.Equal(t, "2026-03-21T17:00:00Z", extra["quota_weekly_reset_at"])
}

func TestFixedQuotaWindows_IgnoreRollingAndDisabled(t *testing.T) {
	extra := map[string]any{
		"quota_daily_limit": 10, "quota_daily_reset_mode": "rolling", "quota_daily_used": 4.0,
		"quota_weekly_limit": 0, "quota_weekly_reset_mode": "fixed", "quota_weekly_used": 8.0,
	}
	NormalizeFixedQuotaWindows(extra, extra, time.Now())
	require.Equal(t, 4.0, extra["quota_daily_used"])
	require.Equal(t, 8.0, extra["quota_weekly_used"])
	require.NotContains(t, extra, "quota_daily_start")
	require.NotContains(t, extra, "quota_weekly_start")
}

// ---------------------------------------------------------------------------
// nextFixedDailyReset
// ---------------------------------------------------------------------------

func TestNextFixedDailyReset_BeforeResetHour(t *testing.T) {
	tz := time.UTC
	// 2026-03-14 06:00 UTC, reset hour = 9
	after := time.Date(2026, 3, 14, 6, 0, 0, 0, tz)
	got := nextFixedDailyReset(9, tz, after)
	want := time.Date(2026, 3, 14, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedDailyReset_AtResetHour(t *testing.T) {
	tz := time.UTC
	// Exactly at reset hour → should return tomorrow
	after := time.Date(2026, 3, 14, 9, 0, 0, 0, tz)
	got := nextFixedDailyReset(9, tz, after)
	want := time.Date(2026, 3, 15, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedDailyReset_AfterResetHour(t *testing.T) {
	tz := time.UTC
	// After reset hour → should return tomorrow
	after := time.Date(2026, 3, 14, 15, 30, 0, 0, tz)
	got := nextFixedDailyReset(9, tz, after)
	want := time.Date(2026, 3, 15, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedDailyReset_MidnightReset(t *testing.T) {
	tz := time.UTC
	// Reset at hour 0 (midnight), currently 23:59
	after := time.Date(2026, 3, 14, 23, 59, 0, 0, tz)
	got := nextFixedDailyReset(0, tz, after)
	want := time.Date(2026, 3, 15, 0, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedDailyReset_NonUTCTimezone(t *testing.T) {
	tz, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	// 2026-03-14 07:00 UTC = 2026-03-14 15:00 CST, reset hour = 9 (CST)
	after := time.Date(2026, 3, 14, 7, 0, 0, 0, time.UTC)
	got := nextFixedDailyReset(9, tz, after)
	// Already past 9:00 CST today → tomorrow 9:00 CST = 2026-03-15 01:00 UTC
	want := time.Date(2026, 3, 15, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

// ---------------------------------------------------------------------------
// lastFixedDailyReset
// ---------------------------------------------------------------------------

func TestLastFixedDailyReset_BeforeResetHour(t *testing.T) {
	tz := time.UTC
	now := time.Date(2026, 3, 14, 6, 0, 0, 0, tz)
	got := lastFixedDailyReset(9, tz, now)
	// Before today's 9:00 → yesterday 9:00
	want := time.Date(2026, 3, 13, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestLastFixedDailyReset_AtResetHour(t *testing.T) {
	tz := time.UTC
	now := time.Date(2026, 3, 14, 9, 0, 0, 0, tz)
	got := lastFixedDailyReset(9, tz, now)
	// At exactly 9:00 → today 9:00
	want := time.Date(2026, 3, 14, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestLastFixedDailyReset_AfterResetHour(t *testing.T) {
	tz := time.UTC
	now := time.Date(2026, 3, 14, 15, 0, 0, 0, tz)
	got := lastFixedDailyReset(9, tz, now)
	// After 9:00 → today 9:00
	want := time.Date(2026, 3, 14, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

// ---------------------------------------------------------------------------
// nextFixedWeeklyReset
// ---------------------------------------------------------------------------

func TestNextFixedWeeklyReset_TargetDayAhead(t *testing.T) {
	tz := time.UTC
	// 2026-03-14 is Saturday (day=6), target = Monday (day=1), hour = 9
	after := time.Date(2026, 3, 14, 10, 0, 0, 0, tz)
	got := nextFixedWeeklyReset(1, 9, tz, after)
	// Next Monday = 2026-03-16
	want := time.Date(2026, 3, 16, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedWeeklyReset_TargetDayToday_BeforeHour(t *testing.T) {
	tz := time.UTC
	// 2026-03-16 is Monday (day=1), target = Monday, hour = 9, before 9:00
	after := time.Date(2026, 3, 16, 6, 0, 0, 0, tz)
	got := nextFixedWeeklyReset(1, 9, tz, after)
	// Today at 9:00
	want := time.Date(2026, 3, 16, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedWeeklyReset_TargetDayToday_AtHour(t *testing.T) {
	tz := time.UTC
	// 2026-03-16 is Monday, target = Monday, hour = 9, exactly at 9:00
	after := time.Date(2026, 3, 16, 9, 0, 0, 0, tz)
	got := nextFixedWeeklyReset(1, 9, tz, after)
	// Next Monday at 9:00
	want := time.Date(2026, 3, 23, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedWeeklyReset_TargetDayToday_AfterHour(t *testing.T) {
	tz := time.UTC
	// 2026-03-16 is Monday, target = Monday, hour = 9, after 9:00
	after := time.Date(2026, 3, 16, 15, 0, 0, 0, tz)
	got := nextFixedWeeklyReset(1, 9, tz, after)
	// Next Monday at 9:00
	want := time.Date(2026, 3, 23, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedWeeklyReset_TargetDayPast(t *testing.T) {
	tz := time.UTC
	// 2026-03-18 is Wednesday (day=3), target = Monday (day=1)
	after := time.Date(2026, 3, 18, 10, 0, 0, 0, tz)
	got := nextFixedWeeklyReset(1, 9, tz, after)
	// Next Monday = 2026-03-23
	want := time.Date(2026, 3, 23, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestNextFixedWeeklyReset_Sunday(t *testing.T) {
	tz := time.UTC
	// 2026-03-14 is Saturday (day=6), target = Sunday (day=0)
	after := time.Date(2026, 3, 14, 10, 0, 0, 0, tz)
	got := nextFixedWeeklyReset(0, 0, tz, after)
	// Next Sunday = 2026-03-15
	want := time.Date(2026, 3, 15, 0, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

// ---------------------------------------------------------------------------
// lastFixedWeeklyReset
// ---------------------------------------------------------------------------

func TestLastFixedWeeklyReset_SameDay_AfterHour(t *testing.T) {
	tz := time.UTC
	// 2026-03-16 is Monday (day=1), target = Monday, hour = 9, now = 15:00
	now := time.Date(2026, 3, 16, 15, 0, 0, 0, tz)
	got := lastFixedWeeklyReset(1, 9, tz, now)
	// Today at 9:00
	want := time.Date(2026, 3, 16, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestLastFixedWeeklyReset_SameDay_BeforeHour(t *testing.T) {
	tz := time.UTC
	// 2026-03-16 is Monday, target = Monday, hour = 9, now = 06:00
	now := time.Date(2026, 3, 16, 6, 0, 0, 0, tz)
	got := lastFixedWeeklyReset(1, 9, tz, now)
	// Last Monday at 9:00 = 2026-03-09
	want := time.Date(2026, 3, 9, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

func TestLastFixedWeeklyReset_DifferentDay(t *testing.T) {
	tz := time.UTC
	// 2026-03-18 is Wednesday (day=3), target = Monday (day=1)
	now := time.Date(2026, 3, 18, 10, 0, 0, 0, tz)
	got := lastFixedWeeklyReset(1, 9, tz, now)
	// Last Monday = 2026-03-16
	want := time.Date(2026, 3, 16, 9, 0, 0, 0, tz)
	assert.Equal(t, want, got)
}

// ---------------------------------------------------------------------------
// isFixedDailyPeriodExpired
// ---------------------------------------------------------------------------

func TestIsFixedDailyPeriodExpired_ZeroPeriodStart(t *testing.T) {
	a := &Account{Extra: map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(9),
		"quota_reset_timezone":   "UTC",
	}}
	assert.True(t, a.isFixedDailyPeriodExpired(time.Time{}))
}

func TestIsFixedDailyPeriodExpired_NotExpired(t *testing.T) {
	a := &Account{Extra: map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(9),
		"quota_reset_timezone":   "UTC",
	}}
	// Period started after the most recent reset → not expired
	// (This test uses a time very close to "now", which is after the last reset)
	periodStart := time.Now().Add(-1 * time.Minute)
	assert.False(t, a.isFixedDailyPeriodExpired(periodStart))
}

func TestIsFixedDailyPeriodExpired_Expired(t *testing.T) {
	a := &Account{Extra: map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(9),
		"quota_reset_timezone":   "UTC",
	}}
	// Period started 3 days ago → definitely expired
	periodStart := time.Now().Add(-72 * time.Hour)
	assert.True(t, a.isFixedDailyPeriodExpired(periodStart))
}

func TestIsFixedDailyPeriodExpired_InvalidTimezone(t *testing.T) {
	a := &Account{Extra: map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(9),
		"quota_reset_timezone":   "Invalid/Timezone",
	}}
	// Invalid timezone falls back to UTC
	periodStart := time.Now().Add(-72 * time.Hour)
	assert.True(t, a.isFixedDailyPeriodExpired(periodStart))
}

// ---------------------------------------------------------------------------
// isFixedWeeklyPeriodExpired
// ---------------------------------------------------------------------------

func TestIsFixedWeeklyPeriodExpired_ZeroPeriodStart(t *testing.T) {
	a := &Account{Extra: map[string]any{
		"quota_weekly_reset_mode": "fixed",
		"quota_weekly_reset_day":  float64(1),
		"quota_weekly_reset_hour": float64(9),
		"quota_reset_timezone":    "UTC",
	}}
	assert.True(t, a.isFixedWeeklyPeriodExpired(time.Time{}))
}

func TestIsFixedWeeklyPeriodExpired_NotExpired(t *testing.T) {
	a := &Account{Extra: map[string]any{
		"quota_weekly_reset_mode": "fixed",
		"quota_weekly_reset_day":  float64(1),
		"quota_weekly_reset_hour": float64(9),
		"quota_reset_timezone":    "UTC",
	}}
	// Period started 1 minute ago → not expired
	periodStart := time.Now().Add(-1 * time.Minute)
	assert.False(t, a.isFixedWeeklyPeriodExpired(periodStart))
}

func TestIsFixedWeeklyPeriodExpired_Expired(t *testing.T) {
	a := &Account{Extra: map[string]any{
		"quota_weekly_reset_mode": "fixed",
		"quota_weekly_reset_day":  float64(1),
		"quota_weekly_reset_hour": float64(9),
		"quota_reset_timezone":    "UTC",
	}}
	// Period started 10 days ago → definitely expired
	periodStart := time.Now().Add(-240 * time.Hour)
	assert.True(t, a.isFixedWeeklyPeriodExpired(periodStart))
}

// ---------------------------------------------------------------------------
// ValidateQuotaResetConfig
// ---------------------------------------------------------------------------

func TestValidateQuotaResetConfig_NilExtra(t *testing.T) {
	assert.NoError(t, ValidateQuotaResetConfig(nil))
}

func TestValidateQuotaResetConfig_EmptyExtra(t *testing.T) {
	assert.NoError(t, ValidateQuotaResetConfig(map[string]any{}))
}

func TestValidateQuotaResetConfig_ValidFixed(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode":  "fixed",
		"quota_daily_reset_hour":  float64(9),
		"quota_weekly_reset_mode": "fixed",
		"quota_weekly_reset_day":  float64(1),
		"quota_weekly_reset_hour": float64(0),
		"quota_reset_timezone":    "Asia/Shanghai",
	}
	assert.NoError(t, ValidateQuotaResetConfig(extra))
}

func TestValidateQuotaResetConfig_ValidRolling(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode":  "rolling",
		"quota_weekly_reset_mode": "rolling",
	}
	assert.NoError(t, ValidateQuotaResetConfig(extra))
}

func TestValidateQuotaResetConfig_InvalidTimezone(t *testing.T) {
	extra := map[string]any{
		"quota_reset_timezone": "Not/A/Timezone",
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_reset_timezone")
}

func TestValidateQuotaResetConfig_InvalidDailyMode(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode": "invalid",
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_daily_reset_mode")
}

func TestValidateQuotaResetConfig_InvalidDailyHour_TooHigh(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_hour": float64(24),
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_daily_reset_hour")
}

func TestValidateQuotaResetConfig_InvalidDailyHour_Negative(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_hour": float64(-1),
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_daily_reset_hour")
}

func TestValidateQuotaResetConfig_InvalidWeeklyMode(t *testing.T) {
	extra := map[string]any{
		"quota_weekly_reset_mode": "unknown",
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_weekly_reset_mode")
}

func TestValidateQuotaResetConfig_InvalidWeeklyDay_TooHigh(t *testing.T) {
	extra := map[string]any{
		"quota_weekly_reset_day": float64(7),
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_weekly_reset_day")
}

func TestValidateQuotaResetConfig_InvalidWeeklyDay_Negative(t *testing.T) {
	extra := map[string]any{
		"quota_weekly_reset_day": float64(-1),
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_weekly_reset_day")
}

func TestValidateQuotaResetConfig_InvalidWeeklyHour(t *testing.T) {
	extra := map[string]any{
		"quota_weekly_reset_hour": float64(25),
	}
	err := ValidateQuotaResetConfig(extra)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "quota_weekly_reset_hour")
}

func TestValidateQuotaResetConfig_BoundaryValues(t *testing.T) {
	// All boundary values should be valid
	extra := map[string]any{
		"quota_daily_reset_hour":  float64(23),
		"quota_weekly_reset_day":  float64(0), // Sunday
		"quota_weekly_reset_hour": float64(0),
		"quota_reset_timezone":    "UTC",
	}
	assert.NoError(t, ValidateQuotaResetConfig(extra))

	extra2 := map[string]any{
		"quota_daily_reset_hour":  float64(0),
		"quota_weekly_reset_day":  float64(6), // Saturday
		"quota_weekly_reset_hour": float64(23),
	}
	assert.NoError(t, ValidateQuotaResetConfig(extra2))
}

// ---------------------------------------------------------------------------
// ComputeQuotaResetAt
// ---------------------------------------------------------------------------

func TestComputeQuotaResetAt_RollingMode_NoResetAt(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode":  "rolling",
		"quota_weekly_reset_mode": "rolling",
	}
	ComputeQuotaResetAt(extra)
	_, hasDailyResetAt := extra["quota_daily_reset_at"]
	_, hasWeeklyResetAt := extra["quota_weekly_reset_at"]
	assert.False(t, hasDailyResetAt, "rolling mode should not set quota_daily_reset_at")
	assert.False(t, hasWeeklyResetAt, "rolling mode should not set quota_weekly_reset_at")
}

func TestComputeQuotaResetAt_RollingMode_ClearsExistingResetAt(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode":  "rolling",
		"quota_weekly_reset_mode": "rolling",
		"quota_daily_reset_at":    "2026-03-14T09:00:00Z",
		"quota_weekly_reset_at":   "2026-03-16T09:00:00Z",
	}
	ComputeQuotaResetAt(extra)
	_, hasDailyResetAt := extra["quota_daily_reset_at"]
	_, hasWeeklyResetAt := extra["quota_weekly_reset_at"]
	assert.False(t, hasDailyResetAt, "rolling mode should remove quota_daily_reset_at")
	assert.False(t, hasWeeklyResetAt, "rolling mode should remove quota_weekly_reset_at")
}

func TestComputeQuotaResetAt_FixedDaily_SetsResetAt(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(9),
		"quota_reset_timezone":   "UTC",
	}
	ComputeQuotaResetAt(extra)
	resetAtStr, ok := extra["quota_daily_reset_at"].(string)
	require.True(t, ok, "quota_daily_reset_at should be set")

	resetAt, err := time.Parse(time.RFC3339, resetAtStr)
	require.NoError(t, err)
	// Reset time should be in the future
	assert.True(t, resetAt.After(time.Now()), "reset_at should be in the future")
	// Reset hour should be 9 UTC
	assert.Equal(t, 9, resetAt.UTC().Hour())
}

func TestComputeQuotaResetAt_FixedWeekly_SetsResetAt(t *testing.T) {
	extra := map[string]any{
		"quota_weekly_reset_mode": "fixed",
		"quota_weekly_reset_day":  float64(1), // Monday
		"quota_weekly_reset_hour": float64(0),
		"quota_reset_timezone":    "UTC",
	}
	ComputeQuotaResetAt(extra)
	resetAtStr, ok := extra["quota_weekly_reset_at"].(string)
	require.True(t, ok, "quota_weekly_reset_at should be set")

	resetAt, err := time.Parse(time.RFC3339, resetAtStr)
	require.NoError(t, err)
	// Reset time should be in the future
	assert.True(t, resetAt.After(time.Now()), "reset_at should be in the future")
	// Reset day should be Monday
	assert.Equal(t, time.Monday, resetAt.UTC().Weekday())
}

func TestComputeQuotaResetAt_FixedDaily_WithTimezone(t *testing.T) {
	tz, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	extra := map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(9),
		"quota_reset_timezone":   "Asia/Shanghai",
	}
	ComputeQuotaResetAt(extra)
	resetAtStr, ok := extra["quota_daily_reset_at"].(string)
	require.True(t, ok)

	resetAt, err := time.Parse(time.RFC3339, resetAtStr)
	require.NoError(t, err)
	// In Shanghai timezone, the hour should be 9
	assert.Equal(t, 9, resetAt.In(tz).Hour())
}

func TestComputeQuotaResetAt_DefaultTimezone(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(12),
	}
	ComputeQuotaResetAt(extra)
	resetAtStr, ok := extra["quota_daily_reset_at"].(string)
	require.True(t, ok)

	resetAt, err := time.Parse(time.RFC3339, resetAtStr)
	require.NoError(t, err)
	// Default timezone is UTC
	assert.Equal(t, 12, resetAt.UTC().Hour())
}

func TestComputeQuotaResetAt_InvalidHour_ClampedToZero(t *testing.T) {
	extra := map[string]any{
		"quota_daily_reset_mode": "fixed",
		"quota_daily_reset_hour": float64(99),
		"quota_reset_timezone":   "UTC",
	}
	ComputeQuotaResetAt(extra)
	resetAtStr, ok := extra["quota_daily_reset_at"].(string)
	require.True(t, ok)

	resetAt, err := time.Parse(time.RFC3339, resetAtStr)
	require.NoError(t, err)
	// Invalid hour → clamped to 0
	assert.Equal(t, 0, resetAt.UTC().Hour())
}
