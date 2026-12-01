//go:build unit

package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

// AC12: historical 1M/2M snapshots and scheduling token-limit extras are
// recognized data, but they must not raise the configured 95%-of-500k default
// threshold. Only the explicit 24h rolling usage decides the gate.
func TestAC12HistoricalSnapshotDoesNotRaiseThreshold(t *testing.T) {
	t.Parallel()
	snapshotAccount := func(id int64, snapshotLimit int64) Account {
		return Account{
			ID:       id,
			Platform: PlatformGrok,
			Type:     AccountTypeOAuth,
			Credentials: map[string]any{
				"subscription_tier": "free",
			},
			Extra: map[string]any{
				// Historical snapshots and scheduler hints from older builds.
				"grok_free_token_limit":   snapshotLimit,
				"grok_sched_token_limit":  snapshotLimit,
				"grok_usage_snapshot":     map[string]any{"free_token_limit": snapshotLimit, "subscription_tier": "free"},
				"grok_entitlement_status": "active",
			},
		}
	}
	accounts := []Account{
		snapshotAccount(1, 1_000_000), // at threshold exactly
		snapshotAccount(2, 2_000_000), // one below threshold
	}
	repo := grokFreeQuotaStatsFixture{load: func(context.Context, []int64, time.Time) (map[int64]*usagestats.AccountStats, error) {
		return map[int64]*usagestats.AccountStats{
			1: {Tokens: 475_000},
			2: {Tokens: 474_999},
		}, nil
	}}
	var gate grokFreeQuotaGate
	cfg := grokFreeQuotaTestConfig(60)

	require.Empty(t, gate.blocked(cfg, repo, accounts), "first miss fails open")
	require.Eventually(t, func() bool {
		return len(gate.blocked(cfg, repo, accounts)) == 1
	}, time.Second, time.Millisecond)
	require.Equal(t, map[int64]struct{}{1: {}}, gate.blocked(cfg, repo, accounts),
		"1M/2M snapshots must not raise the 475k default threshold")
}

// AC12: a prewarmed known entry blocks, an expired entry fails open while the
// usage query is failing, and the account is readmitted once the window drops.
func TestAC12PrewarmOfflineAndRecovery(t *testing.T) {
	t.Parallel()
	account := Account{
		ID: 1, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive,
		Extra: map[string]any{"plan_type": "free"},
	}
	accounts := []Account{account}
	var offline atomic.Bool
	offline.Store(true)
	var loads atomic.Int32
	repo := grokFreeQuotaStatsFixture{load: func(context.Context, []int64, time.Time) (map[int64]*usagestats.AccountStats, error) {
		loads.Add(1)
		if offline.Load() {
			return nil, errors.New("usage store unavailable")
		}
		return map[int64]*usagestats.AccountStats{1: {Tokens: 400_000}}, nil
	}}
	var gate grokFreeQuotaGate
	cfg := grokFreeQuotaTestConfig(0)
	gate.entries = map[int64]grokFreeQuotaGateEntry{
		1: {tokens: 475_000, known: true, checkedAt: time.Now().Add(-48 * time.Hour)},
	}

	// Prewarmed known entry blocks even after 48h because TTL=0 never expires it.
	require.Equal(t, map[int64]struct{}{1: {}}, gate.blocked(cfg, repo, []Account{accounts[0]}))

	// A positive TTL expires the entry; the failing query fails open instead of blocking.
	cfg.Gateway.Grok.FreeQuotaStatsCacheSeconds = 60
	require.Empty(t, gate.blocked(cfg, repo, []Account{accounts[0]}), "stale entry fails open while the query is offline")
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		entry, ok := gate.entries[1]
		return ok && !entry.known && gate.active == 0
	}, time.Second, time.Millisecond)
	require.Empty(t, gate.blocked(cfg, repo, []Account{accounts[0]}), "negative entry fails open")

	// Once the 60s negative cache lapses and the query recovers, the account returns.
	offline.Store(false)
	gate.mu.Lock()
	entry := gate.entries[1]
	entry.checkedAt = time.Now().Add(-2 * grokFreeQuotaNegativeTTL)
	gate.entries[1] = entry
	gate.mu.Unlock()

	before := loads.Load()
	require.Empty(t, gate.blocked(cfg, repo, []Account{accounts[0]}), "recovery miss fails open")
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		entry, ok := gate.entries[1]
		return ok && entry.known && entry.tokens == 400_000
	}, time.Second, time.Millisecond)
	require.Equal(t, before+1, loads.Load(), "recovery must re-query exactly once")
	require.Empty(t, gate.blocked(cfg, repo, []Account{accounts[0]}), "below-threshold usage must not block")

	// The gate only reports scheduling candidates; it must not put the account into an error state.
	require.Equal(t, StatusActive, accounts[0].Status)
	require.Nil(t, accounts[0].Extra["grok_media_eligible"])
	require.Nil(t, accounts[0].Extra["status"])
}
