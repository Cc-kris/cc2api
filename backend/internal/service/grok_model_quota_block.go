package service

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Process-local per-account model soft-blocks for Grok Free usage that names a
// model. Sibling models on the same account stay schedulable, and a later
// observation never shortens a block that is already running longer.
//
// The durable projection is accounts.extra.model_rate_limits[model], written by
// SetModelRateLimit. This store exists to make the monotonic floor and the TTL
// bounds independent of a possibly stale account snapshot; it is per process,
// so multiple instances still learn from their own upstream errors.
type grokModelQuotaBlock struct {
	Until           time.Time
	ClearGeneration uint64
}

const GrokModelQuotaClearGenerationExtraKey = "grok_model_quota_clear_generation"

type grokModelQuotaKey struct {
	accountID int64
	model     string
}

type grokModelQuotaBlockStore struct {
	mu    sync.Mutex
	items map[grokModelQuotaKey]grokModelQuotaBlock
}

var globalGrokModelQuotaBlocks = &grokModelQuotaBlockStore{
	items: make(map[grokModelQuotaKey]grokModelQuotaBlock),
}

// Serialize the durable write and local overlay mutation with an explicit
// clear on this instance. Selection only takes the short overlay lock.
var grokModelQuotaMutations [64]sync.Mutex

func grokModelQuotaMutation(accountID int64) *sync.Mutex {
	return &grokModelQuotaMutations[uint64(accountID)%uint64(len(grokModelQuotaMutations))]
}

func clearAccountModelRateLimits(ctx context.Context, repo AccountRepository, accountID int64) error {
	mutation := grokModelQuotaMutation(accountID)
	mutation.Lock()
	defer mutation.Unlock()
	if err := repo.ClearModelRateLimits(ctx, accountID); err != nil {
		return err
	}
	store := globalGrokModelQuotaBlocks
	store.mu.Lock()
	defer store.mu.Unlock()
	for key := range store.items {
		if key.accountID == accountID {
			delete(store.items, key)
		}
	}
	return nil
}

const (
	grokModelFreeQuotaDefaultTTL = 2 * time.Hour
	grokModelFreeQuotaMinTTL     = 20 * time.Minute
	grokModelFreeQuotaMaxTTL     = 6 * time.Hour
)

func grokModelQuotaBlockKey(accountID int64, model string) grokModelQuotaKey {
	return grokModelQuotaKey{accountID: accountID, model: strings.ToLower(strings.TrimSpace(model))}
}

// grokModelFreeQuotaBlockUntil applies the AC78 TTL band. Free blocks default
// to 2h; an authoritative upstream reset inside (20m, 6h] is honored, while
// shorter, past, or absent resets fall back to the default and longer ones are
// capped at 6h.
func grokModelFreeQuotaBlockUntil(now, reset time.Time, authoritative bool) time.Time {
	until := time.Time{}
	if authoritative && reset.After(now) {
		until = reset
	}
	if !until.After(now.Add(grokModelFreeQuotaMinTTL)) {
		until = now.Add(grokModelFreeQuotaDefaultTTL)
	}
	if max := now.Add(grokModelFreeQuotaMaxTTL); until.After(max) {
		until = max
	}
	return until
}

// markGrokModelQuotaBlock records a model-scoped block and returns the
// effective until. The caller is responsible for bounding a new observation
// through grokModelFreeQuotaBlockUntil; an existing longer block is never
// shortened, including a durable value above the 6h band.
func markGrokModelQuotaBlock(accountID int64, model string, until, now time.Time) time.Time {
	return markGrokModelQuotaBlockWithGeneration(accountID, model, until, now, 0)
}

func markGrokModelQuotaBlockWithGeneration(accountID int64, model string, until, now time.Time, generation uint64) time.Time {
	model = strings.TrimSpace(model)
	if accountID <= 0 || model == "" || until.IsZero() {
		return time.Time{}
	}
	key := grokModelQuotaBlockKey(accountID, model)
	globalGrokModelQuotaBlocks.mu.Lock()
	defer globalGrokModelQuotaBlocks.mu.Unlock()
	if current, ok := globalGrokModelQuotaBlocks.items[key]; ok {
		if current.ClearGeneration > generation {
			return until
		}
		if current.ClearGeneration == generation && current.Until.After(until) {
			until = current.Until
		}
	}
	globalGrokModelQuotaBlocks.items[key] = grokModelQuotaBlock{Until: until, ClearGeneration: generation}
	for itemKey, block := range globalGrokModelQuotaBlocks.items {
		if !block.Until.After(now) {
			delete(globalGrokModelQuotaBlocks.items, itemKey)
		}
	}
	return until
}

// grokModelQuotaBlockUntil returns the effective expiry for account+model, or
// the zero time when no live block exists. Expired entries are dropped.
func grokModelQuotaBlockUntil(accountID int64, model string, now time.Time) time.Time {
	return grokModelQuotaBlockUntilForAccount(accountID, model, 0, now)
}

func grokModelQuotaBlockUntilForAccount(accountID int64, model string, generation uint64, now time.Time) time.Time {
	model = strings.TrimSpace(model)
	if accountID <= 0 || model == "" {
		return time.Time{}
	}
	key := grokModelQuotaBlockKey(accountID, model)
	globalGrokModelQuotaBlocks.mu.Lock()
	defer globalGrokModelQuotaBlocks.mu.Unlock()
	current, ok := globalGrokModelQuotaBlocks.items[key]
	if !ok {
		return time.Time{}
	}
	if !current.Until.After(now) || generation > current.ClearGeneration {
		delete(globalGrokModelQuotaBlocks.items, key)
		return time.Time{}
	}
	return current.Until
}

func accountGrokModelQuotaClearGeneration(account *Account) uint64 {
	if account == nil || account.Extra == nil {
		return 0
	}
	value, _ := account.Extra[GrokModelQuotaClearGenerationExtraKey].(string)
	generation, _ := strconv.ParseUint(value, 10, 64)
	return generation
}

func (a *Account) grokModelQuotaRemaining(model string) time.Duration {
	now := time.Now()
	until := grokModelQuotaBlockUntilForAccount(a.ID, model, accountGrokModelQuotaClearGeneration(a), now)
	if durable := a.modelRateLimitResetAt(model); durable != nil && durable.After(until) {
		until = *durable
	}
	// Free quota is stored under the normalized provider model ID.
	if normalized := strings.ToLower(model); normalized != model {
		if durable := a.modelRateLimitResetAt(normalized); durable != nil && durable.After(until) {
			until = *durable
		}
	}
	if until.After(now) {
		return until.Sub(now)
	}
	return 0
}
