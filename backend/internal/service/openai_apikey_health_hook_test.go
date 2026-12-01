package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func openAIAPIKeyHealthCountingFixture(t *testing.T, cache *openAIAPIKeyHealthCacheStub, repo *openAIAPIKeyHealthAccountRepo, threshold int, cooldown int) *RateLimitService {
	t.Helper()
	encoded, err := json.Marshal(OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 1, FailureThreshold: threshold, CooldownMinutes: cooldown})
	require.NoError(t, err)
	settings := NewSettingService(&openAIAPIKeyHealthSettingRepo{value: string(encoded)}, &config.Config{})
	rl := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)
	rl.SetSettingService(settings)
	rl.SetOpenAIAPIKeyHealthCache(cache)
	return rl
}

// TestOpenAIAPIKeyHealthTripCooldownExpiry asserts the trip sets the account's
// unschedulable window to exactly CooldownMinutes from the trip time.
func TestOpenAIAPIKeyHealthTripCooldownExpiry(t *testing.T) {
	cache := &openAIAPIKeyHealthCacheStub{tripped: true}
	repo := &openAIAPIKeyHealthAccountRepo{}
	rl := openAIAPIKeyHealthCountingFixture(t, cache, repo, 3, 5)
	account := openAIHealthPoolAccount()

	before := time.Now()
	require.True(t, rl.ObserveOpenAIAPIKeyHealthFailure(context.Background(), account, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}))
	after := time.Now()

	require.False(t, repo.until.Before(before.Add(5*time.Minute)), "cooldown must not end before 5 minutes")
	require.False(t, repo.until.After(after.Add(5*time.Minute)), "cooldown must not extend past 5 minutes")
	require.Nil(t, account.TempUnschedulableUntil, "shared Account pointer must not be mutated")
	require.False(t, time.Now().After(repo.until), "cooldown must still be active right after the trip")
}

// TestOpenAIAPIKeyHealthTripKeepsLongerExistingCooldown asserts a trip with a shorter
// cooldown cannot shorten an account that is already blocked for longer.
func TestOpenAIAPIKeyHealthTripKeepsLongerExistingCooldown(t *testing.T) {
	cache := &openAIAPIKeyHealthCacheStub{tripped: true}
	repo := &openAIAPIKeyHealthAccountRepo{}
	rl := openAIAPIKeyHealthCountingFixture(t, cache, repo, 3, 5)
	account := openAIHealthPoolAccount()
	existing := time.Now().Add(60 * time.Minute)
	account.TempUnschedulableUntil = &existing

	require.True(t, rl.ObserveOpenAIAPIKeyHealthFailure(context.Background(), account, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}))
	require.Equal(t, 1, repo.setCalls)
	require.False(t, repo.until.Before(existing), "persisted expiry must not be shorter than the existing block")
	require.Equal(t, existing, *account.TempUnschedulableUntil, "caller account must keep its own expiry")
}

// TestOpenAIAPIKeyHealthTripFloorsAtStoredRowNotStaleSnapshot asserts a caller holding a stale
// Account snapshot (no cooldown) still publishes the longer expiry already stored in the row.
func TestOpenAIAPIKeyHealthTripFloorsAtStoredRowNotStaleSnapshot(t *testing.T) {
	cache := &openAIAPIKeyHealthCacheStub{tripped: true}
	storedUntil := time.Now().Add(60 * time.Minute)
	repo := &openAIAPIKeyHealthAccountRepo{stored: &Account{ID: 1, TempUnschedulableUntil: &storedUntil}}
	rl := openAIAPIKeyHealthCountingFixture(t, cache, repo, 3, 5)
	account := openAIHealthPoolAccount()

	require.True(t, rl.ObserveOpenAIAPIKeyHealthFailure(context.Background(), account, &UpstreamFailoverError{StatusCode: http.StatusBadGateway}))
	require.Equal(t, 1, repo.setCalls)
	require.False(t, repo.until.Before(storedUntil), "published expiry must not be shorter than the stored row")
	require.Nil(t, account.TempUnschedulableUntil, "stale caller snapshot must not be mutated")
}

// TestOpenAIAPIKeyHealthReportHookGateAndClassification drives the production reporter
// through the same gate the handler call sites use, so each attempt is counted at most once.
func TestOpenAIAPIKeyHealthReportHookGateAndClassification(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		success    bool
		wantRecord int
	}{
		{name: "account scoped 502 is counted", err: &UpstreamFailoverError{StatusCode: http.StatusBadGateway, Scope: GatewayFailureScopeAccount}, wantRecord: 1},
		{name: "image upstream 503 is counted", err: &OpenAIImagesUpstreamError{StatusCode: http.StatusServiceUnavailable, Message: "busy"}, wantRecord: 1},
		{name: "request scoped 529 is not counted", err: &UpstreamFailoverError{StatusCode: 529, Scope: GatewayFailureScopeRequest}},
		{name: "provider scoped 429 is not counted", err: &UpstreamFailoverError{StatusCode: http.StatusTooManyRequests, Scope: GatewayFailureScopeProvider}},
		{name: "credential 401 is not counted", err: &UpstreamFailoverError{StatusCode: http.StatusUnauthorized, Stage: GatewayFailureStageAccountAuth, Scope: GatewayFailureScopeAccount}},
		{name: "client 400 is not counted", err: &UpstreamFailoverError{StatusCode: http.StatusBadRequest, Scope: GatewayFailureScopeAccount}},
		{name: "canceled request is not counted", err: context.Canceled},
		{name: "unclassified error is not counted", err: errors.New("boom")},
		{name: "success never records", err: nil, success: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cache := &openAIAPIKeyHealthCacheStub{}
			repo := &openAIAPIKeyHealthAccountRepo{}
			rl := openAIAPIKeyHealthCountingFixture(t, cache, repo, 100, 5)
			gw := &OpenAIGatewayService{rateLimitService: rl}
			account := openAIHealthPoolAccount()

			if tt.success {
				gw.ReportOpenAIAccountScheduleResultForAccount(account, true, nil)
			} else if fe, ok := tt.err.(*UpstreamFailoverError); !ok || fe.ShouldReportAccountScheduleFailure() {
				gw.ReportOpenAIAccountScheduleResultForAccount(account, false, nil, tt.err)
			}
			require.Equal(t, tt.wantRecord, cache.recordCalls)
			require.Zero(t, repo.setCalls, "threshold is 100, so no trip is expected")
		})
	}
}
