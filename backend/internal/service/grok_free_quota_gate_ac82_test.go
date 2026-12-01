//go:build unit

package service

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

// AC82: sweeper TTL<=0 disables sweeping, and a positive TTL evicts entries
// older than max(20×TTL, 5m). Age equal to the retention is kept.

func TestAC82GrokFreeQuotaSweepDisabledForNonPositiveTTL(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, ttl := range []time.Duration{0, -time.Second} {
		entries := map[int64]grokFreeQuotaGateEntry{
			1: {checkedAt: now.Add(-1000 * time.Hour), known: true, tokens: 1},
			2: {checkedAt: now.Add(-1000 * time.Hour)},
		}
		sweepGrokFreeQuotaGateEntries(entries, now, ttl)
		require.Len(t, entries, 2, "ttl=%s must not sweep", ttl)
	}
}

func TestAC82GrokFreeQuotaSweepRetentionIsMaxOf20xTTLAnd5m(t *testing.T) {
	t.Parallel()
	now := time.Now()
	cases := []struct {
		name      string
		ttl       time.Duration
		retention time.Duration
	}{
		{name: "sub-floor ttl uses 5m", ttl: time.Second, retention: 5 * time.Minute},
		{name: "ttl where 20x equals floor", ttl: 15 * time.Second, retention: 5 * time.Minute},
		{name: "ttl 30s scales to 10m", ttl: 30 * time.Second, retention: 10 * time.Minute},
		{name: "ttl 1h scales to 20h", ttl: time.Hour, retention: 20 * time.Hour},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries := map[int64]grokFreeQuotaGateEntry{
				1: {checkedAt: now.Add(-tc.retention), known: true},
				2: {checkedAt: now.Add(-tc.retention - time.Second), known: true},
			}
			sweepGrokFreeQuotaGateEntries(entries, now, tc.ttl)
			require.Contains(t, entries, int64(1), "age equal to retention must be kept")
			require.NotContains(t, entries, int64(2), "age past retention must be evicted")
		})
	}
}

func TestAC82GrokFreeQuotaSweepHugeTTLDoesNotOverflow(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, ttl := range []time.Duration{
		grokFreeQuotaGateMaxDuration / 20,
		grokFreeQuotaGateMaxDuration/20 + 1,
		grokFreeQuotaGateMaxDuration,
	} {
		entries := map[int64]grokFreeQuotaGateEntry{
			1: {checkedAt: now.Add(-100 * 365 * 24 * time.Hour), known: true},
		}
		sweepGrokFreeQuotaGateEntries(entries, now, ttl)
		require.Contains(t, entries, int64(1), "ttl=%s retention must not wrap and evict a 100y entry", ttl)
	}
}

func TestAC82GrokFreeQuotaRefreshSweepsOnlyWithPositiveTTL(t *testing.T) {
	t.Parallel()
	repo := grokFreeQuotaStatsFixture{load: func(context.Context, []int64, time.Time) (map[int64]*usagestats.AccountStats, error) {
		return map[int64]*usagestats.AccountStats{}, nil
	}}
	now := time.Now()

	t.Run("ttl zero keeps stale entries", func(t *testing.T) {
		t.Parallel()
		var gate grokFreeQuotaGate
		gate.entries = map[int64]grokFreeQuotaGateEntry{99: {checkedAt: now.Add(-time.Hour), known: true}}
		gate.loading = map[int64]struct{}{1: {}}
		gate.active = 1
		gate.refresh(repo, []int64{1}, time.Hour, 0)
		require.Contains(t, gate.entries, int64(99))
		require.Contains(t, gate.entries, int64(1))
		require.Zero(t, gate.active)
	})

	t.Run("positive ttl sweeps entries past retention on refresh", func(t *testing.T) {
		t.Parallel()
		var gate grokFreeQuotaGate
		gate.entries = map[int64]grokFreeQuotaGateEntry{
			98: {checkedAt: now.Add(-time.Minute), known: true},
			99: {checkedAt: now.Add(-time.Hour), known: true},
		}
		gate.loading = map[int64]struct{}{1: {}}
		gate.active = 1
		gate.refresh(repo, []int64{1}, time.Hour, time.Minute)
		require.Contains(t, gate.entries, int64(98), "entry within 5m retention must be kept")
		require.NotContains(t, gate.entries, int64(99), "entry past 5m retention must be swept")
		require.Contains(t, gate.entries, int64(1))
	})
}

func TestAC82GrokFreeQuotaStaleRefreshCoalescesConcurrentCallers(t *testing.T) {
	t.Parallel()
	account := Account{ID: 1, Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: map[string]any{"plan_type": "free"}}
	var loads atomic.Int32
	release := make(chan struct{})
	defer close(release)
	repo := grokFreeQuotaStatsFixture{load: func(ctx context.Context, _ []int64, _ time.Time) (map[int64]*usagestats.AccountStats, error) {
		loads.Add(1)
		select {
		case <-release:
			return map[int64]*usagestats.AccountStats{1: {Tokens: 500_000}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	var gate grokFreeQuotaGate
	gate.entries = map[int64]grokFreeQuotaGateEntry{1: {tokens: 1, known: true, checkedAt: time.Now().Add(-2 * time.Minute)}}
	cfg := grokFreeQuotaTestConfig(60)

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Stale entries fail open while the refresh is pending.
			_ = gate.blocked(cfg, repo, []Account{account})
		}()
	}
	wg.Wait()

	require.Eventually(t, func() bool { return loads.Load() == 1 }, time.Second, time.Millisecond)
	for range 8 {
		require.Empty(t, gate.blocked(cfg, repo, []Account{account}), "stale entry must fail open during refresh")
	}
	require.Equal(t, int32(1), loads.Load(), "concurrent stale callers must share one in-flight refresh")

	release <- struct{}{}
	require.Eventually(t, func() bool {
		gate.mu.Lock()
		defer gate.mu.Unlock()
		return gate.active == 0 && len(gate.loading) == 0
	}, time.Second, time.Millisecond)
	require.Equal(t, map[int64]struct{}{1: {}}, gate.blocked(cfg, repo, []Account{account}))
}
