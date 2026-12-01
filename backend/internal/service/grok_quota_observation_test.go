//go:build unit

package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/stretchr/testify/require"
)

func TestGrokQuotaObservationRebasesPartialBillingOntoLatestGoodWindow(t *testing.T) {
	started := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	oldPercent, latestPercent, monthlyLimit := 2.0, 41.0, 2900.0
	persisted := &xai.BillingSummary{Source: "billing_probe", UsagePercent: &latestPercent, WeeklyUpdatedAt: started.Format(time.RFC3339)}
	incoming := &xai.BillingSummary{
		Source: "billing_probe", Partial: true, FailedWindows: []string{"weekly"}, StatusCode: http.StatusOK,
		WeeklyStatusCode: http.StatusBadGateway, MonthlyStatusCode: http.StatusOK,
		UsagePercent: &oldPercent, MonthlyLimitCents: &monthlyLimit, MonthlyUpdatedAt: started.Add(time.Second).Format(time.RFC3339),
	}
	patch := MergeGrokQuotaProbeObservation(map[string]any{grokBillingExtraKey: persisted}, GrokQuotaProbeObservation{StartedAt: started, Billing: incoming})
	got, ok := patch[grokBillingExtraKey].(*xai.BillingSummary)
	require.True(t, ok)
	require.Equal(t, latestPercent, *got.UsagePercent)
	require.Equal(t, persisted.WeeklyUpdatedAt, got.WeeklyUpdatedAt)
	require.Equal(t, monthlyLimit, *got.MonthlyLimitCents)
	require.Equal(t, incoming.MonthlyUpdatedAt, got.MonthlyUpdatedAt)
	require.Equal(t, http.StatusBadGateway, got.WeeklyStatusCode)
	require.Equal(t, []string{"weekly"}, got.FailedWindows)
	require.Equal(t, oldPercent, *incoming.UsagePercent)
}

func TestGrokQuotaObservationSuccessWithNegativeEntitlementIsNotRecovery(t *testing.T) {
	started := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	patch := MergeGrokQuotaProbeObservation(nil, GrokQuotaProbeObservation{StartedAt: started, Active: &xai.QuotaSnapshot{
		ObservationSource: "active_probe", StatusCode: http.StatusOK, EntitlementStatus: "verification_required",
	}})
	state, ok := grokQuotaObservationFromExtra(patch)
	require.True(t, ok)
	require.True(t, state.ActiveOKAt.IsZero())
	got := NewGrokQuotaFetcher().BuildUsageInfo(&Account{Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: patch})
	require.True(t, got.IsForbidden)
	require.True(t, got.NeedsVerify)
}
