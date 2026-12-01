package service

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
)

const (
	grokFreeQuotaQueryTimeout     = 5 * time.Second
	grokFreeQuotaNegativeTTL      = time.Minute
	grokFreeQuotaConcurrentLoads  = 4
	grokFreeQuotaSweepInterval    = 5 * time.Minute
	grokFreeQuotaGateMinRetention = 5 * time.Minute
	grokFreeQuotaGateMaxDuration  = time.Duration(1<<63 - 1)
)

type grokFreeQuotaGateEntry struct {
	tokens    int64
	checkedAt time.Time
	known     bool
}

// This cache is only for the local rolling token budget, not provider billing
// periods, header quota snapshots, or the operator's scheduling thresholds.
type grokFreeQuotaGate struct {
	mu        sync.Mutex
	entries   map[int64]grokFreeQuotaGateEntry
	loading   map[int64]struct{}
	active    int
	lastSweep time.Time
}

func isExplicitGrokFreeOAuthAccount(account *Account) bool {
	if account == nil || !account.IsGrokOAuth() || account.ID <= 0 {
		return false
	}
	for _, tier := range []string{
		account.GetCredential("subscription_tier"), account.GetCredential("plan_type"),
		account.GetExtraString("subscription_tier"), account.GetExtraString("plan_type"),
	} {
		if strings.EqualFold(strings.TrimSpace(tier), "free") {
			return true
		}
	}
	return false
}

// blocked returns only the results observed before scheduling asynchronous
// refresh. Missing, expired, and negative entries all fail open.
func (g *grokFreeQuotaGate) blocked(cfg *config.Config, repo UsageLogRepository, accounts []Account) map[int64]struct{} {
	if cfg == nil || repo == nil || !cfg.Gateway.Grok.FreeQuotaSoftGateEnabled {
		return nil
	}
	settings := cfg.Gateway.Grok
	percent := int64(settings.FreeQuotaSoftGatePercent)
	limit := settings.FreeQuotaTokenLimit
	if limit <= 0 || percent < 1 || percent > 100 {
		return nil
	}
	// Avoid overflowing when the configured limit is close to MaxInt64.
	threshold := limit/100*percent + limit%100*percent/100
	window := time.Duration(settings.FreeQuotaWindowHours) * time.Hour
	ttl := time.Duration(settings.FreeQuotaStatsCacheSeconds) * time.Second
	if threshold <= 0 || window <= 0 || ttl < 0 {
		return nil
	}

	var blocked map[int64]struct{}
	var fetch []int64
	now := time.Now()
	locked := false
	for i := range accounts {
		account := &accounts[i]
		if !isExplicitGrokFreeOAuthAccount(account) {
			continue
		}
		if !locked {
			g.mu.Lock()
			locked = true
		}
		id := account.ID
		if entry, ok := g.entries[id]; ok && entry.fresh(now, ttl) {
			if entry.known && entry.tokens >= threshold {
				if blocked == nil {
					blocked = make(map[int64]struct{})
				}
				blocked[id] = struct{}{}
			}
			continue
		}
		if g.active >= grokFreeQuotaConcurrentLoads {
			continue
		}
		if _, pending := g.loading[id]; pending {
			continue
		}
		if g.loading == nil {
			g.loading = make(map[int64]struct{})
		}
		g.loading[id] = struct{}{}
		fetch = append(fetch, id)
	}
	if locked {
		if len(fetch) > 0 {
			g.active++
		}
		g.mu.Unlock()
	}
	if len(fetch) > 0 {
		go g.refresh(repo, fetch, window, ttl)
	}
	return blocked
}

func (e grokFreeQuotaGateEntry) fresh(now time.Time, ttl time.Duration) bool {
	if ttl == 0 {
		if e.known {
			return true
		}
		ttl = grokFreeQuotaNegativeTTL
	}
	return now.Sub(e.checkedAt) < ttl
}

// sweepGrokFreeQuotaGateEntries evicts entries older than max(20*ttl, 5m), keeping
// entries whose age equals the retention. Sweeping is disabled when ttl <= 0.
// Lookup expiry (fresh) is separate and is not affected by this sweep.
func sweepGrokFreeQuotaGateEntries(entries map[int64]grokFreeQuotaGateEntry, now time.Time, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	retention := grokFreeQuotaGateMinRetention
	if ttl > grokFreeQuotaGateMaxDuration/20 {
		retention = grokFreeQuotaGateMaxDuration
	} else if scaled := 20 * ttl; scaled > retention {
		retention = scaled
	}
	for id, entry := range entries {
		if now.Sub(entry.checkedAt) > retention {
			delete(entries, id)
		}
	}
}

func (g *grokFreeQuotaGate) refresh(repo UsageLogRepository, ids []int64, window, ttl time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), grokFreeQuotaQueryTimeout)
	defer cancel()
	stats, err := queryGrokFreeQuotaWindowStats(ctx, repo, ids, time.Now().Add(-window))
	now := time.Now()
	g.mu.Lock()
	if g.entries == nil {
		g.entries = make(map[int64]grokFreeQuotaGateEntry)
	}
	if now.Sub(g.lastSweep) >= grokFreeQuotaSweepInterval {
		sweepGrokFreeQuotaGateEntries(g.entries, now, ttl)
		g.lastSweep = now
	}
	for _, id := range ids {
		entry := grokFreeQuotaGateEntry{checkedAt: now, known: err == nil}
		if err == nil && stats[id] != nil {
			entry.tokens = stats[id].Tokens
		}
		g.entries[id] = entry
		delete(g.loading, id)
	}
	g.active--
	g.mu.Unlock()
	if err != nil {
		slog.Warn("grok_free_quota_soft_gate_stats_failed", "account_count", len(ids), "error", err)
	}
}

func queryGrokFreeQuotaWindowStats(ctx context.Context, repo UsageLogRepository, ids []int64, start time.Time) (map[int64]*usagestats.AccountStats, error) {
	if batch, ok := repo.(accountWindowStatsBatchReader); ok {
		return batch.GetAccountWindowStatsBatch(ctx, ids, start)
	}
	statsByID := make(map[int64]*usagestats.AccountStats, len(ids))
	for _, id := range ids {
		stats, err := repo.GetAccountWindowStats(ctx, id, start)
		if err != nil {
			return nil, err
		}
		statsByID[id] = stats
	}
	return statsByID, nil
}
