//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

type grokFreeQuotaStatsFixture struct {
	UsageLogRepository
	load func(context.Context, []int64, time.Time) (map[int64]*usagestats.AccountStats, error)
}

func (r grokFreeQuotaStatsFixture) GetAccountWindowStatsBatch(ctx context.Context, ids []int64, start time.Time) (map[int64]*usagestats.AccountStats, error) {
	return r.load(ctx, ids, start)
}

func grokFreeQuotaTestConfig(ttl int) *config.Config {
	return &config.Config{Gateway: config.GatewayConfig{Grok: config.GatewayGrokConfig{
		FreeQuotaSoftGateEnabled: true, FreeQuotaTokenLimit: 500_000, FreeQuotaSoftGatePercent: 95,
		FreeQuotaWindowHours: 24, FreeQuotaStatsCacheSeconds: ttl,
	}}}
}

func TestGrokFreeQuotaGateUsesOnlyExplicitFreeOAuth(t *testing.T) {
	accounts := []Account{
		{ID: 1, Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{"subscription_tier": " Free "}},
		{ID: 2, Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: map[string]any{"plan_type": "free"}},
		{ID: 3, Platform: PlatformGrok, Type: AccountTypeAPIKey, Credentials: map[string]any{"subscription_tier": "free"}},
		{ID: 4, Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{"subscription_tier": "basic"}},
		{ID: 5, Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: map[string]any{"grok_sched_token_limit": 500_000}},
		{ID: 6, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{"plan_type": "free"}},
	}
	windowStarts := make(chan time.Time, 1)
	loadedIDs := make(chan []int64, 1)
	start := time.Now()
	repo := grokFreeQuotaStatsFixture{load: func(_ context.Context, ids []int64, window time.Time) (map[int64]*usagestats.AccountStats, error) {
		loadedIDs <- ids
		windowStarts <- window
		return map[int64]*usagestats.AccountStats{1: {Tokens: 475_000}, 2: {Tokens: 474_999}}, nil
	}}
	var gate grokFreeQuotaGate
	cfg := grokFreeQuotaTestConfig(60)
	require.Empty(t, gate.blocked(cfg, repo, accounts), "first refresh must fail open")
	select {
	case ids := <-loadedIDs:
		require.Equal(t, []int64{1, 2}, ids)
	case <-time.After(time.Second):
		t.Fatal("the rolling usage stats were not requested")
	}
	require.Eventually(t, func() bool {
		return len(gate.blocked(cfg, repo, accounts)) == 1
	}, time.Second, time.Millisecond)
	require.WithinDuration(t, start.Add(-24*time.Hour), <-windowStarts, time.Second)
	require.Equal(t, map[int64]struct{}{1: {}}, gate.blocked(cfg, repo, accounts))
}

func TestGrokFreeQuotaGateZeroTTLAndNegativeCache(t *testing.T) {
	account := Account{ID: 1, Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: map[string]any{"plan_type": "free"}}
	calls := make(chan struct{}, 2)
	repo := grokFreeQuotaStatsFixture{load: func(context.Context, []int64, time.Time) (map[int64]*usagestats.AccountStats, error) {
		calls <- struct{}{}
		return nil, errors.New("usage temporarily unavailable")
	}}
	var gate grokFreeQuotaGate
	cfg := grokFreeQuotaTestConfig(0)
	gate.entries = map[int64]grokFreeQuotaGateEntry{1: {tokens: 475_000, known: true, checkedAt: time.Now().Add(-48 * time.Hour)}}
	require.Len(t, gate.blocked(cfg, repo, []Account{account}), 1, "known results are not expired when TTL=0")
	cfg.Gateway.Grok.FreeQuotaStatsCacheSeconds = 60
	require.Empty(t, gate.blocked(cfg, repo, []Account{account}), "expired results fail open")
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		entry, ok := gate.entries[1]
		return ok && !entry.known && gate.active == 0
	}, time.Second, time.Millisecond)
	cfg.Gateway.Grok.FreeQuotaStatsCacheSeconds = 0
	for range 10 {
		require.Empty(t, gate.blocked(cfg, repo, []Account{account}), "negative results fail open")
	}
	gate.mu.Lock()
	active := gate.active
	gate.mu.Unlock()
	require.Zero(t, active, "negative result suppresses repeated lookups even when TTL=0")
	require.Len(t, calls, 1)
}

func TestGrokFreeQuotaGateConcurrentMissCoalesces(t *testing.T) {
	account := Account{ID: 1, Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: map[string]any{"plan_type": "free"}}
	loaded := make(chan struct{}, 1)
	release := make(chan struct{})
	defer close(release)
	repo := grokFreeQuotaStatsFixture{load: func(ctx context.Context, _ []int64, _ time.Time) (map[int64]*usagestats.AccountStats, error) {
		loaded <- struct{}{}
		select {
		case <-release:
			return nil, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	var gate grokFreeQuotaGate
	cfg := grokFreeQuotaTestConfig(60)
	for range 10 {
		require.Empty(t, gate.blocked(cfg, repo, []Account{account}))
	}
	select {
	case <-loaded:
	case <-time.After(time.Second):
		t.Fatal("the rolling usage stats were not requested")
	}
	gate.mu.Lock()
	active := gate.active
	gate.mu.Unlock()
	require.Equal(t, 1, active)
}

func TestGrokFreeQuotaGateTierChangeAndEmptyRefresh(t *testing.T) {
	// A blocked entry for an account that is no longer explicit free must not block it,
	// and a free account with no usage rows refreshes to known zero tokens.
	now := time.Now()
	requested := make(chan []int64, 4)
	repo := grokFreeQuotaStatsFixture{load: func(_ context.Context, ids []int64, _ time.Time) (map[int64]*usagestats.AccountStats, error) {
		requested <- append([]int64(nil), ids...)
		return map[int64]*usagestats.AccountStats{}, nil
	}}
	var gate grokFreeQuotaGate
	gate.entries = map[int64]grokFreeQuotaGateEntry{1: {tokens: 500_000, known: true, checkedAt: now}}
	cfg := grokFreeQuotaTestConfig(60)
	paid := Account{ID: 1, Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{"plan_type": "basic"}}
	free := Account{ID: 2, Platform: PlatformGrok, Type: AccountTypeOAuth, Credentials: map[string]any{"plan_type": "free"}}

	require.Empty(t, gate.blocked(cfg, repo, []Account{paid}), "a previously blocked entry must not block a non-free account")
	require.Empty(t, gate.blocked(cfg, repo, []Account{free}), "first miss for a free account fails open")
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		entry, ok := gate.entries[2]
		return ok && entry.known && entry.tokens == 0 && gate.active == 0
	}, time.Second, time.Millisecond)
	require.Empty(t, gate.blocked(cfg, repo, []Account{free}), "known zero usage must not block")
	select {
	case ids := <-requested:
		require.Equal(t, []int64{2}, ids, "only the explicit free account is looked up")
	case <-time.After(time.Second):
		t.Fatal("the rolling usage stats were not requested")
	}
	require.Empty(t, requested, "no further lookups while the known entry is fresh")
}
