//go:build unit

package service

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

// refreshSweepFixture returns an empty successful batch so refresh only runs the
// eviction pass and stores a fresh entry for the requested id.
func refreshSweepFixture() grokFreeQuotaStatsFixture {
	return grokFreeQuotaStatsFixture{load: func(context.Context, []int64, time.Time) (map[int64]*usagestats.AccountStats, error) {
		return map[int64]*usagestats.AccountStats{}, nil
	}}
}

// sweepOnce runs one refresh cycle (which triggers the sweep, since lastSweep is zero)
// for id 99 and reports which seeded ids survived.
func sweepOnce(g *grokFreeQuotaGate, ttl time.Duration) map[int64]bool {
	g.mu.Lock()
	g.active = 1
	g.mu.Unlock()
	g.refresh(refreshSweepFixture(), []int64{99}, time.Hour, ttl)
	g.mu.Lock()
	defer g.mu.Unlock()
	kept := make(map[int64]bool, len(g.entries))
	for id := range g.entries {
		kept[id] = true
	}
	return kept
}

func TestGrokFreeQuotaGateSweepRetentionPositiveTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		ttl := 60 * time.Second // retention = max(20*ttl, 5m) = 20m
		g := &grokFreeQuotaGate{entries: map[int64]grokFreeQuotaGateEntry{
			1: {tokens: 1, known: true, checkedAt: now.Add(-6 * time.Minute)},              // older than 6m, inside 20m
			2: {tokens: 1, known: true, checkedAt: now.Add(-20 * time.Minute)},             // equality is kept
			3: {tokens: 1, known: true, checkedAt: now.Add(-20*time.Minute - time.Second)}, // past retention
		}}
		kept := sweepOnce(g, ttl)
		require.True(t, kept[1], "6m-old entry with 60s TTL must survive until 20m")
		require.True(t, kept[2], "age exactly equal to retention is kept")
		require.False(t, kept[3], "age beyond retention is evicted")
	})
}

func TestGrokFreeQuotaGateSweepRetentionFloorsAtFiveMinutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		ttl := time.Second // 20*ttl = 20s, floored to 5m
		g := &grokFreeQuotaGate{entries: map[int64]grokFreeQuotaGateEntry{
			1: {known: true, checkedAt: now.Add(-5 * time.Minute)},
			2: {known: true, checkedAt: now.Add(-5*time.Minute - time.Second)},
		}}
		kept := sweepOnce(g, ttl)
		require.True(t, kept[1])
		require.False(t, kept[2])
	})
}

func TestGrokFreeQuotaGateSweepZeroTTLDoesNotSweep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		g := &grokFreeQuotaGate{entries: map[int64]grokFreeQuotaGateEntry{
			1: {known: true, checkedAt: now.Add(-48 * time.Hour)},
			2: {known: false, checkedAt: now.Add(-6 * time.Minute)}, // negative entry, 60s negative TTL
		}}
		kept := sweepOnce(g, 0)
		require.True(t, kept[1], "TTL=0 must not sweep known entries")
		require.True(t, kept[2], "TTL=0 must not sweep negative entries")
	})
}

func TestGrokFreeQuotaGateSweepHugeTTLDoesNotOverflow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		ttl := time.Duration(9_000_000_000) * time.Second // 20*ttl overflows int64 if multiplied naively
		g := &grokFreeQuotaGate{entries: map[int64]grokFreeQuotaGateEntry{
			1: {known: true, checkedAt: now.Add(-time.Hour)},
		}}
		kept := sweepOnce(g, ttl)
		require.True(t, kept[1], "overflowed retention must not evict a fresh entry")
	})
}
