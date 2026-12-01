//go:build unit

package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

// A billing probe must be newer to replace the media eligibility snapshot.
// Replacing that snapshot does not clear the independent usage denial.
func TestGrokMediaAC43BillingTimingBoundary(t *testing.T) {
	t.Parallel()

	t1 := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)
	t3 := t2.Add(time.Minute)
	usage := 10.0
	limit := 15_000.0

	forbidden := &xai.BillingSummary{
		Source:            "billing_probe",
		StatusCode:        http.StatusForbidden,
		WeeklyStatusCode:  http.StatusForbidden,
		MonthlyStatusCode: http.StatusForbidden,
	}
	paidOK := &xai.BillingSummary{
		Source:            "billing_probe",
		StatusCode:        http.StatusOK,
		WeeklyStatusCode:  http.StatusOK,
		MonthlyStatusCode: http.StatusOK,
		UsagePercent:      &usage,
		MonthlyLimitCents: &limit,
	}

	apply := func(t *testing.T, extra map[string]any, probe GrokQuotaProbeObservation) (map[string]any, bool) {
		t.Helper()
		patch := MergeGrokQuotaProbeObservation(extra, probe)
		if patch == nil {
			return extra, false
		}
		next := make(map[string]any, len(extra)+len(patch))
		for k, v := range extra {
			next[k] = v
		}
		for k, v := range patch {
			next[k] = v
		}
		return next, true
	}
	eligibility := func(extra map[string]any) (bool, string) {
		account := &Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: extra}
		return account.GrokMediaGenerationEligibility()
	}

	extra, wrote := apply(t, map[string]any{}, GrokQuotaProbeObservation{StartedAt: t2, Billing: forbidden})
	require.True(t, wrote)
	eligible, reason := eligibility(extra)
	require.False(t, eligible)
	require.Equal(t, "billing_forbidden", reason)

	t.Run("delayed older successful probe does not clear forbidden", func(t *testing.T) {
		got, wrote := apply(t, extra, GrokQuotaProbeObservation{StartedAt: t1, Billing: paidOK})
		require.False(t, wrote, "an older probe must not write a billing patch")
		eligible, reason := eligibility(got)
		require.False(t, eligible)
		require.Equal(t, "billing_forbidden", reason)
	})

	t.Run("equal-time successful probe does not clear forbidden", func(t *testing.T) {
		got, wrote := apply(t, extra, GrokQuotaProbeObservation{StartedAt: t2, Billing: paidOK})
		require.False(t, wrote, "equal start time is not strictly newer")
		eligible, reason := eligibility(got)
		require.False(t, eligible)
		require.Equal(t, "billing_forbidden", reason)
	})

	t.Run("strictly newer paid probe updates eligibility but preserves usage denial", func(t *testing.T) {
		got, wrote := apply(t, extra, GrokQuotaProbeObservation{StartedAt: t3, Billing: paidOK})
		require.True(t, wrote)
		eligible, reason := eligibility(got)
		require.True(t, eligible)
		require.Equal(t, "eligible", reason)

		state, ok := grokQuotaObservationFromExtra(got)
		require.True(t, ok)
		var info UsageInfo
		state.applyUsage(&info)
		require.True(t, info.IsForbidden)
		require.Equal(t, "forbidden", info.ForbiddenType)
	})
}
