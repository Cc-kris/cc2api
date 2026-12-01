//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestGrokAC78SpendingLimitRecoversAtBillingReset(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		periodEnd time.Duration
		want      time.Duration
	}{
		{"billing reset", http.StatusForbidden, `{"code":"personal-team-blocked:spending-limit"}`, 48 * time.Hour, 48 * time.Hour},
		{"missing reset", 402, `{"error":{"message":"You have run out of credits"}}`, 0, 10 * time.Minute},
		{"expired reset and rewritten status", 429, `{"message":"Credits exhausted"}`, -time.Hour, 10 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{ID: 78488, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true}
			before := time.Now()
			if tc.periodEnd != 0 {
				account.Extra = map[string]any{grokBillingExtraKey: map[string]any{"period_end": before.Add(tc.periodEnd).UTC().Format(time.RFC3339)}}
			}
			repo := &grokQuotaAccountRepo{}
			svc := &OpenAIGatewayService{accountRepo: repo}
			svc.handleGrokAccountUpstreamError(context.Background(), account, tc.status, nil, []byte(tc.body))
			require.Equal(t, 1, repo.rateLimitedCalls)
			require.WithinDuration(t, before.Add(tc.want), repo.lastRateLimitResetAt, time.Second)
			require.Zero(t, repo.tempUnschedCalls)
			require.True(t, account.Schedulable)
			require.Equal(t, StatusActive, account.Status)
			require.False(t, accountGrokNeedsReauth(account))
			require.NotContains(t, repo.updates[account.ID], grokNeedsReauthExtraKey)
		})
	}
}

func TestGrokAC78SpendingLimitPoolAndUnclassifiedControls(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pool       bool
		status     int
		body       string
		wantReason string
	}{
		{"pool", true, 403, `{"error":"spending limit reached"}`, ""},
		{"bare payment required", false, 402, `{"error":"payment required"}`, "grok payment required"},
		{"entitlement", false, 403, `{"error":"access denied"}`, "grok access or entitlement denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{ID: 78489, Platform: PlatformGrok, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Credentials: map[string]any{"pool_mode": tc.pool}}
			repo := &grokQuotaAccountRepo{}
			svc := &OpenAIGatewayService{accountRepo: repo}
			svc.handleGrokAccountUpstreamError(context.Background(), account, tc.status, nil, []byte(tc.body))
			require.Zero(t, repo.rateLimitedCalls)
			require.Equal(t, tc.wantReason, repo.lastTempUnschedReason)
			require.False(t, accountGrokNeedsReauth(account))
		})
	}
}

func TestGrokAC78LegacyReauthMarkerSurfacesAndClearsOnRefresh(t *testing.T) {
	account := &Account{ID: 78490, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Extra: map[string]any{
		grokNeedsReauthExtraKey:       true,
		grokNeedsReauthReasonExtraKey: "spending_limit",
		grokNeedsReauthAtExtraKey:     "2026-11-27T00:00:00Z",
		"unrelated":                   "keep",
	}}
	usage := NewGrokQuotaFetcher().BuildUsageInfo(account)
	require.True(t, usage.NeedsReauth)
	require.Equal(t, "spending_limit", usage.ErrorCode)

	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	svc := NewTokenRefreshService(repo, nil, nil, nil, nil, &tokenCacheInvalidatorStub{}, nil, testConfig(), nil)
	require.False(t, svc.postRefreshActions(context.Background(), account))
	require.Equal(t, map[string]any{grokNeedsReauthExtraKey: false, grokNeedsReauthReasonExtraKey: "", grokNeedsReauthAtExtraKey: ""}, repo.lastExtraUpdates)
	require.Equal(t, "keep", account.Extra["unrelated"])
	require.False(t, accountGrokReauthMarked(account))
	require.False(t, svc.postRefreshActions(context.Background(), account))
	require.Equal(t, 1, repo.updateExtraCalls)
}
