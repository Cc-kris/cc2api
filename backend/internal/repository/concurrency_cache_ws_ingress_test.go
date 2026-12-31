package repository

import (
	"context"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestConcurrencyCache_WSIngressLeaseLifecycleAndActiveIndex_V12R65(t *testing.T) {
	ctx := context.Background()
	cache, mr, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	const apiKeyID = int64(4201)

	// Acquire up to cap=2.
	ok, err := cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-1", 60)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-2", 60)
	require.NoError(t, err)
	require.True(t, ok)

	// Cap exceeded rejects 3rd concurrent lease.
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-3", 60)
	require.NoError(t, err)
	require.False(t, ok)

	// Active index contains apiKeyID.
	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.NoError(t, err)

	// Refresh extends existing lease and returns false for unknown lease.
	refreshed, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "lease-1", 60)
	require.NoError(t, err)
	require.True(t, refreshed)

	refreshed, err = cache.RefreshWSIngressSlot(ctx, apiKeyID, "missing-lease", 60)
	require.NoError(t, err)
	require.False(t, refreshed)

	// Release one slot frees capacity for lease-3 while keeping active index alive.
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-1"))
	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.NoError(t, err)

	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-3", 60)
	require.NoError(t, err)
	require.True(t, ok)

	// Releasing all remaining slots atomically deletes slot key and removes active index member.
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-2"))
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-3"))
	// Extra release is idempotent and never errors.
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-3"))

	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.ErrorIs(t, err, redis.Nil)
	exists, err := rdb.Exists(ctx, wsIngressAPIKeySlotKey(apiKeyID)).Result()
	require.NoError(t, err)
	require.Equal(t, int64(0), exists)

	// Expiration test: miniredis fast-forward + SetTime expires slot and advances
	// Redis TIME so index reconciliation removes the expired member atomically.
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 1, "lease-exp", 2)
	require.NoError(t, err)
	require.True(t, ok)

	mr.FastForward(5 * time.Second)
	mr.SetTime(time.Now().Add(5 * time.Second))
	require.NoError(t, cache.CleanupExpiredAccountSlotKeys(ctx))
	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "4201").Result()
	require.ErrorIs(t, err, redis.Nil, "expired WS ingress active index member must be reconciled")

	refreshed, err = cache.RefreshWSIngressSlot(ctx, apiKeyID, "lease-exp", 60)
	require.NoError(t, err)
	require.False(t, refreshed, "expired lease must fail refresh so renewer triggers lease loss")

	// P1-1: Startup cleanup on Replica B MUST preserve Replica A's active WS leases
	// and maintain the shared aggregate connection cap across both replicas.
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "replicaA:lease-a", 60)
	require.NoError(t, err)
	require.True(t, ok)

	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "replicaB:"))

	refreshedA, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "replicaA:lease-a", 60)
	require.NoError(t, err)
	require.True(t, refreshedA, "starting Replica B must preserve Replica A's live WS ingress lease")

	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "replicaB:lease-b", 60)
	require.NoError(t, err)
	require.True(t, ok)

	// Aggregate cap of 2 is enforced across Replica A + Replica B.
	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "replicaB:lease-c", 60)
	require.NoError(t, err)
	require.False(t, ok, "aggregate cap across replicas must reject 3rd lease")
}

// TestConcurrencyCache_WSIngressRealRedis_MultiReplicaAndAtomicIndex_V12R65
// verifies P1-1 (multi-replica 64-connection aggregate cap preserved across
// Replica B startup) and P1-2 (atomic Lua slot+active-index maintenance under
// concurrent Acquire/Refresh/Release/Reconcile) against local Redis 8.8.0.
func TestConcurrencyCache_WSIngressRealRedis_MultiReplicaAndAtomicIndex_V12R65(t *testing.T) {
	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{
		Addr: "127.0.0.1:6379",
		DB:   15,
	})
	t.Cleanup(func() { _ = rdb.Close() })

	pingCtx, pingCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err := rdb.Ping(pingCtx).Err()
	pingCancel()
	if err != nil {
		t.Skipf("local Redis 127.0.0.1:6379 unavailable: %v", err)
	}

	cache, ok := NewConcurrencyCache(rdb, 15, 900).(*concurrencyCache)
	require.True(t, ok)

	// Use unique high API key IDs isolated to this test run and clean them up.
	baseKeyID := int64(900000000) + (time.Now().UnixNano() % 10000000)
	capKeyID := baseKeyID
	raceKeyID := baseKeyID + 1
	cleanupKeys := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rdb.Del(cleanCtx, wsIngressAPIKeySlotKey(capKeyID), wsIngressAPIKeySlotKey(raceKeyID)).Err()
		_ = rdb.ZRem(cleanCtx, wsIngressActiveIndexKey,
			strconv.FormatInt(capKeyID, 10),
			strconv.FormatInt(raceKeyID, 10),
		).Err()
	}
	cleanupKeys()
	t.Cleanup(cleanupKeys)

	t.Run("P1-1 multi-replica startup preserves Replica A leases and enforces 64 cap", func(t *testing.T) {
		const maxConns = 64
		// Replica A acquires 40 active leases.
		for i := 0; i < 40; i++ {
			acq, acqErr := cache.AcquireWSIngressSlot(ctx, capKeyID, maxConns, fmt.Sprintf("replicaA-lease-%d", i), 60)
			require.NoError(t, acqErr)
			require.True(t, acq)
		}

		// Replica B starts up and runs CleanupStaleProcessSlots with its own prefix.
		require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "replicaB-"))

		// All 40 Replica A leases must still be alive and refreshable.
		for i := 0; i < 40; i++ {
			ref, refErr := cache.RefreshWSIngressSlot(ctx, capKeyID, fmt.Sprintf("replicaA-lease-%d", i), 60)
			require.NoError(t, refErr)
			require.True(t, ref, "Replica A lease %d must survive Replica B startup", i)
		}

		// Replica B acquires the remaining 24 slots to reach the exact aggregate cap of 64.
		for i := 0; i < 24; i++ {
			acq, acqErr := cache.AcquireWSIngressSlot(ctx, capKeyID, maxConns, fmt.Sprintf("replicaB-lease-%d", i), 60)
			require.NoError(t, acqErr)
			require.True(t, acq)
		}

		// 65th connection across the fleet MUST be rejected.
		acq65, acqErr := cache.AcquireWSIngressSlot(ctx, capKeyID, maxConns, "replicaB-lease-65", 60)
		require.NoError(t, acqErr)
		require.False(t, acq65, "65th connection must be rejected by aggregate 64-connection cap")

		// Releasing all 64 leases atomically removes slot key and active index member.
		for i := 0; i < 40; i++ {
			require.NoError(t, cache.ReleaseWSIngressSlot(ctx, capKeyID, fmt.Sprintf("replicaA-lease-%d", i)))
		}
		for i := 0; i < 24; i++ {
			require.NoError(t, cache.ReleaseWSIngressSlot(ctx, capKeyID, fmt.Sprintf("replicaB-lease-%d", i)))
		}
		_, scoreErr := rdb.ZScore(ctx, wsIngressActiveIndexKey, strconv.FormatInt(capKeyID, 10)).Result()
		require.ErrorIs(t, scoreErr, redis.Nil)
		slotExists, existsErr := rdb.Exists(ctx, wsIngressAPIKeySlotKey(capKeyID)).Result()
		require.NoError(t, existsErr)
		require.Equal(t, int64(0), slotExists)
	})

	t.Run("P1-2 atomic Lua Acquire Refresh Release Reconcile interleaving leaves zero TOCTOU drift", func(t *testing.T) {
		const (
			workers    = 12
			iterations = 40
			maxConns   = 8
		)
		var (
			wg           sync.WaitGroup
			inFlight     atomic.Int64
			peakInFlight atomic.Int64
			stopReconcil = make(chan struct{})
		)

		// Force active index entry to appear expired concurrently while workers acquire/release
		// so reconcileExpiredWSIngressIndex constantly races with Acquire/Refresh/Release.
		reconcilerDone := make(chan struct{})
		go func() {
			defer close(reconcilerDone)
			member := strconv.FormatInt(raceKeyID, 10)
			for {
				select {
				case <-stopReconcil:
					return
				default:
					_ = rdb.ZAdd(ctx, wsIngressActiveIndexKey, redis.Z{Score: 1, Member: member}).Err()
					_ = cache.reconcileExpiredWSIngressIndex(ctx)
				}
			}
		}()

		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func(workerID int) {
				defer wg.Done()
				for i := 0; i < iterations; i++ {
					leaseID := fmt.Sprintf("w%d-i%d", workerID, i)
					acquired, acqErr := cache.AcquireWSIngressSlot(ctx, raceKeyID, maxConns, leaseID, 60)
					require.NoError(t, acqErr)
					if !acquired {
						continue
					}
					cur := inFlight.Add(1)
					for {
						prev := peakInFlight.Load()
						if cur <= prev || peakInFlight.CompareAndSwap(prev, cur) {
							break
						}
					}
					refreshed, refErr := cache.RefreshWSIngressSlot(ctx, raceKeyID, leaseID, 60)
					require.NoError(t, refErr)
					require.True(t, refreshed, "live lease must remain refreshable under concurrent reconcile")

					inFlight.Add(-1)
					require.NoError(t, cache.ReleaseWSIngressSlot(ctx, raceKeyID, leaseID))
				}
			}(w)
		}

		wg.Wait()
		close(stopReconcil)
		<-reconcilerDone

		require.LessOrEqual(t, peakInFlight.Load(), int64(maxConns), "concurrent live leases must never exceed cap")

		// Final reconcile ensures exact clean state: zero slot key and zero active index member.
		require.NoError(t, cache.reconcileExpiredWSIngressIndex(ctx))
		// Release any stray index entry if the last ZAdd(Score:1) happened right after last Release
		// before final reconcile: reconcileExpiredWSIngressIndex just cleaned it atomically!
		slotExists, existsErr := rdb.Exists(ctx, wsIngressAPIKeySlotKey(raceKeyID)).Result()
		require.NoError(t, existsErr)
		require.Equal(t, int64(0), slotExists, "slot key must be deleted once all leases are released")
		_, scoreErr := rdb.ZScore(ctx, wsIngressActiveIndexKey, strconv.FormatInt(raceKeyID, 10)).Result()
		require.ErrorIs(t, scoreErr, redis.Nil, "active index must not retain or resurrect empty key")

		// One more Acquire + immediate Reconcile check: live lease must NEVER lose its active index entry.
		acq, acqErr := cache.AcquireWSIngressSlot(ctx, raceKeyID, maxConns, "survivor-lease", 60)
		require.NoError(t, acqErr)
		require.True(t, acq)
		member := strconv.FormatInt(raceKeyID, 10)
		require.NoError(t, rdb.ZAdd(ctx, wsIngressActiveIndexKey, redis.Z{Score: 1, Member: member}).Err())
		require.NoError(t, cache.reconcileExpiredWSIngressIndex(ctx))
		score, scoreErr := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
		require.NoError(t, scoreErr, "reconcile must preserve active index when a live lease exists")
		require.Greater(t, score, float64(time.Now().Unix()), "reconcile must restore future expiry score for live lease")
		require.NoError(t, cache.ReleaseWSIngressSlot(ctx, raceKeyID, "survivor-lease"))
	})
}

func TestConcurrencyCache_WSIngressMixedTTL_Release60sPreserves120s_V12R65(t *testing.T) {
	ctx := context.Background()
	cache, mr, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	const apiKeyID = int64(4299)
	member := strconv.FormatInt(apiKeyID, 10)
	slotKey := wsIngressAPIKeySlotKey(apiKeyID)

	ok, err := cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-120", 120)
	require.NoError(t, err)
	require.True(t, ok)

	ok, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-60", 60)
	require.NoError(t, err)
	require.True(t, ok)

	score120, err := rdb.ZScore(ctx, slotKey, "lease-120").Result()
	require.NoError(t, err)
	score60, err := rdb.ZScore(ctx, slotKey, "lease-60").Result()
	require.NoError(t, err)
	require.GreaterOrEqual(t, score120-score60, float64(55), "slot ZSET must store absolute per-lease expiry scores")

	idxScore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, score120, idxScore, "active index score must derive from maximum remaining expiry")

	// Advance 75s: lease-60 is expired (<= now), lease-120 still has ~45s remaining.
	mr.FastForward(75 * time.Second)
	mr.SetTime(time.Now().Add(75 * time.Second))

	// Releasing the 60s lease MUST NOT evict the valid 120s lease.
	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, apiKeyID, "lease-60"))

	remainingScore, err := rdb.ZScore(ctx, slotKey, "lease-120").Result()
	require.NoError(t, err, "valid 120s lease must survive releasing a 60s lease after 75s")
	require.Equal(t, score120, remainingScore)

	idxScoreAfterRelease, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, score120, idxScoreAfterRelease)

	// Reconcile also preserves the valid 120s lease and restores its expiry on active index.
	require.NoError(t, rdb.ZAdd(ctx, wsIngressActiveIndexKey, redis.Z{Score: 1, Member: member}).Err())
	require.NoError(t, cache.reconcileExpiredWSIngressIndex(ctx))
	idxScoreAfterReconcile, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, score120, idxScoreAfterReconcile)

	refreshed, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "lease-120", 120)
	require.NoError(t, err)
	require.True(t, refreshed, "surviving 120s lease must remain refreshable")
}

func TestConcurrencyCache_WSIngressRealRedis_MixedTTLRelease60sPreserves120s(t *testing.T) {
	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{
		Addr: "127.0.0.1:6379",
		DB:   15,
	})
	t.Cleanup(func() { _ = rdb.Close() })

	pingCtx, pingCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err := rdb.Ping(pingCtx).Err()
	pingCancel()
	if err != nil {
		t.Skipf("local Redis 127.0.0.1:6379 unavailable: %v", err)
	}

	cache, ok := NewConcurrencyCache(rdb, 15, 900).(*concurrencyCache)
	require.True(t, ok)

	keyID := int64(920000000) + (time.Now().UnixNano() % 10000000)
	slotKey := wsIngressAPIKeySlotKey(keyID)
	member := strconv.FormatInt(keyID, 10)
	cleanup := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rdb.Del(cleanCtx, slotKey).Err()
		_ = rdb.ZRem(cleanCtx, wsIngressActiveIndexKey, member).Err()
	}
	cleanup()
	t.Cleanup(cleanup)

	// Acquire a 120s lease and a 60s lease on the same API key (cap=2).
	acq120, err := cache.AcquireWSIngressSlot(ctx, keyID, 2, "lease-120s", 120)
	require.NoError(t, err)
	require.True(t, acq120)

	acq60, err := cache.AcquireWSIngressSlot(ctx, keyID, 2, "lease-60s", 60)
	require.NoError(t, err)
	require.True(t, acq60)

	score120, err := rdb.ZScore(ctx, slotKey, "lease-120s").Result()
	require.NoError(t, err)
	score60, err := rdb.ZScore(ctx, slotKey, "lease-60s").Result()
	require.NoError(t, err)
	require.GreaterOrEqual(t, score120-score60, float64(55), "live Redis ZSET must store per-lease absolute expiry scores")

	// Acquiring the 60s lease MUST NOT shorten slotKey TTL below lease-120s's remaining TTL.
	keyTTL, err := rdb.TTL(ctx, slotKey).Result()
	require.NoError(t, err)
	require.Greater(t, keyTTL, 90*time.Second, "acquiring a 60s lease must not shorten slotKey TTL for a live 120s lease")

	idxScore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, score120, idxScore)

	// Simulate lease-120s being acquired 75s ago with 45s remaining (now+45),
	// which under the old relative-score (now-60) script would have been evicted
	// when releasing a 60s lease!
	nowUnix, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)
	remaining120Expiry := float64(nowUnix + 45)
	require.NoError(t, rdb.ZAdd(ctx, slotKey, redis.Z{Score: remaining120Expiry, Member: "lease-120s"}).Err())
	require.NoError(t, rdb.ZAdd(ctx, slotKey, redis.Z{Score: float64(nowUnix - 5), Member: "lease-60s-expired"}).Err())

	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, keyID, "lease-60s"))

	// lease-60s and lease-60s-expired are gone; lease-120s survives with exact expiry.
	_, err = rdb.ZScore(ctx, slotKey, "lease-60s").Result()
	require.ErrorIs(t, err, redis.Nil)
	_, err = rdb.ZScore(ctx, slotKey, "lease-60s-expired").Result()
	require.ErrorIs(t, err, redis.Nil)

	got120, err := rdb.ZScore(ctx, slotKey, "lease-120s").Result()
	require.NoError(t, err, "releasing 60s lease on live Redis must never evict valid 120s lease")
	require.Equal(t, remaining120Expiry, got120)

	idxScore, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, remaining120Expiry, idxScore)

	// Reconcile also preserves lease-120s and restores its expiry on active index.
	require.NoError(t, rdb.ZAdd(ctx, wsIngressActiveIndexKey, redis.Z{Score: 1, Member: member}).Err())
	require.NoError(t, cache.reconcileExpiredWSIngressIndex(ctx))
	idxScore, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, remaining120Expiry, idxScore)

	refreshed, err := cache.RefreshWSIngressSlot(ctx, keyID, "lease-120s", 120)
	require.NoError(t, err)
	require.True(t, refreshed)

	require.NoError(t, cache.ReleaseWSIngressSlot(ctx, keyID, "lease-120s"))
	exists, err := rdb.Exists(ctx, slotKey).Result()
	require.NoError(t, err)
	require.Equal(t, int64(0), exists)
}

func TestConcurrencyCache_WSIngressRejectedAcquireAndMissingRefreshDoNotExtendTTL(t *testing.T) {
	ctx := context.Background()

	t.Run("rejected acquire with longer TTL does not extend active index score or key TTL", func(t *testing.T) {
		cache, mr, rdb := newConcurrencyIndexTestCache(t, 15, 900)
		mr.SetTime(time.Unix(1700000000, 0))

		const apiKeyID = int64(4301)
		slotKey := wsIngressAPIKeySlotKey(apiKeyID)
		member := strconv.FormatInt(apiKeyID, 10)

		acquired, err := cache.AcquireWSIngressSlot(ctx, apiKeyID, 1, "lease-short-30s", 30)
		require.NoError(t, err)
		require.True(t, acquired)

		shortScore, err := rdb.ZScore(ctx, slotKey, "lease-short-30s").Result()
		require.NoError(t, err)
		idxScoreBefore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
		require.NoError(t, err)
		require.Equal(t, shortScore, idxScoreBefore)
		ttlBefore, err := rdb.TTL(ctx, slotKey).Result()
		require.NoError(t, err)
		require.Greater(t, ttlBefore, time.Duration(0))
		require.LessOrEqual(t, ttlBefore, 30*time.Second)

		// Cap is full (maxConns=1); requesting a longer 120s lease must be rejected
		// and must NOT extend active-index score or slot key TTL to 120s.
		acquired, err = cache.AcquireWSIngressSlot(ctx, apiKeyID, 1, "lease-rejected-120s", 120)
		require.NoError(t, err)
		require.False(t, acquired)

		_, err = rdb.ZScore(ctx, slotKey, "lease-rejected-120s").Result()
		require.ErrorIs(t, err, redis.Nil)

		idxScoreAfter, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
		require.NoError(t, err)
		require.Equal(t, shortScore, idxScoreAfter, "rejected acquire must not extend active-index score")

		ttlAfter, err := rdb.TTL(ctx, slotKey).Result()
		require.NoError(t, err)
		require.Greater(t, ttlAfter, time.Duration(0))
		require.LessOrEqual(t, ttlAfter, 30*time.Second, "rejected acquire must not extend slot key TTL")
	})

	t.Run("stale or missing refresh with longer TTL does not extend active index score or key TTL", func(t *testing.T) {
		cache, mr, rdb := newConcurrencyIndexTestCache(t, 15, 900)
		mr.SetTime(time.Unix(1700000000, 0))

		const apiKeyID = int64(4302)
		slotKey := wsIngressAPIKeySlotKey(apiKeyID)
		member := strconv.FormatInt(apiKeyID, 10)

		acquired, err := cache.AcquireWSIngressSlot(ctx, apiKeyID, 2, "lease-short-30s", 30)
		require.NoError(t, err)
		require.True(t, acquired)

		shortScore, err := rdb.ZScore(ctx, slotKey, "lease-short-30s").Result()
		require.NoError(t, err)
		idxScoreBefore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
		require.NoError(t, err)
		require.Equal(t, shortScore, idxScoreBefore)
		ttlBefore, err := rdb.TTL(ctx, slotKey).Result()
		require.NoError(t, err)
		require.Greater(t, ttlBefore, time.Duration(0))
		require.LessOrEqual(t, ttlBefore, 30*time.Second)

		// Refreshing a missing/stale lease with a 120s TTL must return false
		// and must NOT extend active-index score or slot key TTL to 120s.
		refreshed, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "lease-missing-120s", 120)
		require.NoError(t, err)
		require.False(t, refreshed)

		_, err = rdb.ZScore(ctx, slotKey, "lease-missing-120s").Result()
		require.ErrorIs(t, err, redis.Nil)

		idxScoreAfter, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
		require.NoError(t, err)
		require.Equal(t, shortScore, idxScoreAfter, "missing refresh must not extend active-index score")

		ttlAfter, err := rdb.TTL(ctx, slotKey).Result()
		require.NoError(t, err)
		require.Greater(t, ttlAfter, time.Duration(0))
		require.LessOrEqual(t, ttlAfter, 30*time.Second, "missing refresh must not extend slot key TTL")
	})

	t.Run("missing refresh on slot with only expired members cleans up slot key and active index", func(t *testing.T) {
		cache, mr, rdb := newConcurrencyIndexTestCache(t, 15, 900)
		now := time.Unix(1700000100, 0)
		mr.SetTime(now)

		const apiKeyID = int64(4303)
		slotKey := wsIngressAPIKeySlotKey(apiKeyID)
		member := strconv.FormatInt(apiKeyID, 10)

		require.NoError(t, rdb.ZAdd(ctx, slotKey, redis.Z{
			Score:  float64(now.Unix() - 5),
			Member: "lease-already-expired",
		}).Err())
		require.NoError(t, rdb.Expire(ctx, slotKey, 60*time.Second).Err())
		require.NoError(t, rdb.ZAdd(ctx, wsIngressActiveIndexKey, redis.Z{
			Score:  float64(now.Unix() + 60),
			Member: member,
		}).Err())

		refreshed, err := cache.RefreshWSIngressSlot(ctx, apiKeyID, "lease-missing-120s", 120)
		require.NoError(t, err)
		require.False(t, refreshed)

		exists, err := rdb.Exists(ctx, slotKey).Result()
		require.NoError(t, err)
		require.Equal(t, int64(0), exists, "empty slot key after pruning must be deleted")

		_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
		require.ErrorIs(t, err, redis.Nil, "active-index entry must be removed when no live leases remain")
	})
}

func TestConcurrencyCache_WSIngressRealRedis_RejectedAcquireAndMissingRefreshDoNotExtendTTL(t *testing.T) {
	ctx := context.Background()
	rdb := redis.NewClient(&redis.Options{
		Addr: "127.0.0.1:6379",
		DB:   15,
	})
	t.Cleanup(func() { _ = rdb.Close() })

	pingCtx, pingCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	err := rdb.Ping(pingCtx).Err()
	pingCancel()
	if err != nil {
		t.Skipf("local Redis 127.0.0.1:6379 unavailable: %v", err)
	}

	cache, ok := NewConcurrencyCache(rdb, 15, 900).(*concurrencyCache)
	require.True(t, ok)

	keyID := int64(930000000) + (time.Now().UnixNano() % 10000000)
	slotKey := wsIngressAPIKeySlotKey(keyID)
	member := strconv.FormatInt(keyID, 10)
	cleanup := func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rdb.Del(cleanCtx, slotKey).Err()
		_ = rdb.ZRem(cleanCtx, wsIngressActiveIndexKey, member).Err()
	}
	cleanup()
	t.Cleanup(cleanup)

	acquired, err := cache.AcquireWSIngressSlot(ctx, keyID, 1, "lease-short-30s", 30)
	require.NoError(t, err)
	require.True(t, acquired)

	shortScore, err := rdb.ZScore(ctx, slotKey, "lease-short-30s").Result()
	require.NoError(t, err)

	// 1. Rejected acquire with 120s TTL must not extend active-index score or key TTL.
	acquired, err = cache.AcquireWSIngressSlot(ctx, keyID, 1, "lease-rejected-120s", 120)
	require.NoError(t, err)
	require.False(t, acquired)

	idxScore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, shortScore, idxScore)

	keyTTL, err := rdb.TTL(ctx, slotKey).Result()
	require.NoError(t, err)
	require.Greater(t, keyTTL, time.Duration(0))
	require.LessOrEqual(t, keyTTL, 30*time.Second)

	// 2. Missing refresh with 120s TTL must not extend active-index score or key TTL.
	refreshed, err := cache.RefreshWSIngressSlot(ctx, keyID, "lease-missing-120s", 120)
	require.NoError(t, err)
	require.False(t, refreshed)

	idxScore, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, member).Result()
	require.NoError(t, err)
	require.Equal(t, shortScore, idxScore)

	keyTTL, err = rdb.TTL(ctx, slotKey).Result()
	require.NoError(t, err)
	require.Greater(t, keyTTL, time.Duration(0))
	require.LessOrEqual(t, keyTTL, 30*time.Second)
}

func TestConcurrencyCache_WSIngressReconcile_ZRangeArgsBatchAndExpiry(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	hook := &recordRedisZRangeHook{}
	rdb.AddHook(hook)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	// 1. Live future lease: must never be touched by expired-index reconciliation.
	const liveFutureKeyID = int64(88001)
	ok, err := cache.AcquireWSIngressSlot(ctx, liveFutureKeyID, 2, "live-future", 120)
	require.NoError(t, err)
	require.True(t, ok)
	liveFutureMember := strconv.FormatInt(liveFutureKeyID, 10)
	liveFutureScore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, liveFutureMember).Result()
	require.NoError(t, err)
	require.Greater(t, int64(liveFutureScore), now)

	// 2. Live lease with backdated index score: included in first batch and refreshed back to > now.
	const liveStaleKeyID = int64(88002)
	ok, err = cache.AcquireWSIngressSlot(ctx, liveStaleKeyID, 2, "live-stale-idx", 120)
	require.NoError(t, err)
	require.True(t, ok)
	liveStaleMember := strconv.FormatInt(liveStaleKeyID, 10)
	require.NoError(t, rdb.ZAdd(ctx, wsIngressActiveIndexKey, redis.Z{Score: float64(now - 20), Member: liveStaleMember}).Err())

	// 3. Invalid member + expired empty members exceeding activeIndexCleanupBatchSize by 3 total.
	expiredCount := activeIndexCleanupBatchSize + 1
	expiredMembers := make([]redis.Z, 0, expiredCount+1)
	expiredMembers = append(expiredMembers, redis.Z{Score: float64(now - 15), Member: "not-a-ws-key"})
	for i := 1; i <= expiredCount; i++ {
		expiredMembers = append(expiredMembers, redis.Z{
			Score:  float64(now - 10),
			Member: strconv.Itoa(70000 + i),
		})
	}
	require.NoError(t, rdb.ZAdd(ctx, wsIngressActiveIndexKey, expiredMembers...).Err())

	// Pass 1 processes at most activeIndexCleanupBatchSize expired candidates.
	beforePass1, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)
	hook.reset()
	require.NoError(t, cache.reconcileExpiredWSIngressIndex(ctx))
	pass1Cmds := hook.snapshot()
	afterPass1, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	requireZRangeArgsScoreCmd(t, pass1Cmds, wsIngressActiveIndexKey, beforePass1, afterPass1, activeIndexCleanupBatchSize)
	requireRedisCmdArg(t, pass1Cmds, wsIngressAPIKeySlotKey(liveStaleKeyID))
	requireNoRedisCmdArg(t, pass1Cmds, wsIngressAPIKeySlotKey(liveFutureKeyID))
	requireNoRedisCmdArg(t, pass1Cmds, liveFutureMember)

	// Invalid member removed; liveStaleKeyID restored to future score and still refreshable.
	_, err = rdb.ZScore(ctx, wsIngressActiveIndexKey, "not-a-ws-key").Result()
	require.ErrorIs(t, err, redis.Nil)
	refreshedScore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, liveStaleMember).Result()
	require.NoError(t, err)
	require.Greater(t, int64(refreshedScore), now)
	refreshed, err := cache.RefreshWSIngressSlot(ctx, liveStaleKeyID, "live-stale-idx", 120)
	require.NoError(t, err)
	require.True(t, refreshed)

	// 3 expired numeric members + 2 live members remain after pass 1.
	remaining, err := rdb.ZCard(ctx, wsIngressActiveIndexKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 5, remaining)

	// Pass 2 clears the remaining 3 expired members while keeping both live leases intact
	// and never issuing reconcile commands against future-score members.
	beforePass2, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)
	hook.reset()
	require.NoError(t, cache.reconcileExpiredWSIngressIndex(ctx))
	pass2Cmds := hook.snapshot()
	afterPass2, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	requireZRangeArgsScoreCmd(t, pass2Cmds, wsIngressActiveIndexKey, beforePass2, afterPass2, activeIndexCleanupBatchSize)
	requireNoRedisCmdArg(t, pass2Cmds, wsIngressAPIKeySlotKey(liveFutureKeyID))
	requireNoRedisCmdArg(t, pass2Cmds, liveFutureMember)
	requireNoRedisCmdArg(t, pass2Cmds, wsIngressAPIKeySlotKey(liveStaleKeyID))
	requireNoRedisCmdArg(t, pass2Cmds, liveStaleMember)

	remaining, err = rdb.ZCard(ctx, wsIngressActiveIndexKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 2, remaining)

	gotFutureScore, err := rdb.ZScore(ctx, wsIngressActiveIndexKey, liveFutureMember).Result()
	require.NoError(t, err)
	require.Equal(t, liveFutureScore, gotFutureScore)
}
