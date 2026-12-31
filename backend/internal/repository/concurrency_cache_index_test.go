package repository

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

type failRedisCmdHook struct {
	failFn func(cmd redis.Cmder) error
}

func (h *failRedisCmdHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *failRedisCmdHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		if h.failFn != nil {
			if err := h.failFn(cmd); err != nil {
				cmd.SetErr(err)
				return err
			}
		}
		return next(ctx, cmd)
	}
}

func (h *failRedisCmdHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return next
}

func newConcurrencyIndexTestCache(t *testing.T, slotTTLMinutes int, waitQueueTTLSeconds int) (*concurrencyCache, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache, ok := NewConcurrencyCache(rdb, slotTTLMinutes, waitQueueTTLSeconds).(*concurrencyCache)
	require.True(t, ok)
	return cache, mr, rdb
}

func TestConcurrencyCache_AllTimeLuaScriptsReplicateCommands(t *testing.T) {
	expectedCounts := map[string]int{
		"concurrency_cache.go":    12,
		"session_limit_cache.go":  4,
		"user_msg_queue_cache.go": 2,
	}

	fset := token.NewFileSet()
	for filename, wantCount := range expectedCounts {
		file, err := parser.ParseFile(fset, filename, nil, 0)
		require.NoError(t, err, "parse %s", filename)

		timeScripts := 0
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "NewScript" || len(call.Args) != 1 {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			script, err := strconv.Unquote(lit.Value)
			require.NoError(t, err)
			stripped := stripLuaLineComments(script)
			if !strings.Contains(stripped, "redis.call('TIME')") && !strings.Contains(stripped, `redis.call("TIME")`) {
				return true
			}
			timeScripts++
			repIdx := strings.Index(stripped, "redis.replicate_commands()")
			firstCallIdx := strings.Index(stripped, "redis.call(")
			require.GreaterOrEqual(t, repIdx, 0, "%s: Lua script calling TIME must invoke redis.replicate_commands()", filename)
			require.Less(t, repIdx, firstCallIdx, "%s: redis.replicate_commands() must precede any redis.call()", filename)
			return true
		})
		require.Equal(t, wantCount, timeScripts, "%s: unexpected count of TIME-using Lua scripts", filename)
	}
}

func stripLuaLineComments(script string) string {
	lines := strings.Split(script, "\n")
	for i, line := range lines {
		if idx := strings.Index(line, "--"); idx >= 0 {
			lines[i] = line[:idx]
		}
	}
	return strings.Join(lines, "\n")
}

func TestConcurrencyCache_ActiveIndex_AccountAndUserLifecycle(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	// Account slot acquire/release
	ok, err := cache.AcquireAccountSlot(ctx, 610, 2, "req-610")
	require.NoError(t, err)
	require.True(t, ok)

	score, err := rdb.ZScore(ctx, accountActiveIndexKey, "610").Result()
	require.NoError(t, err)
	require.Greater(t, int64(score), now)

	require.NoError(t, cache.ReleaseAccountSlot(ctx, 610, "req-610"))
	_, err = rdb.ZScore(ctx, accountActiveIndexKey, "610").Result()
	require.ErrorIs(t, err, redis.Nil)

	// Account wait increment/decrement
	ok, err = cache.IncrementAccountWaitCount(ctx, 611, 2)
	require.NoError(t, err)
	require.True(t, ok)
	score, err = rdb.ZScore(ctx, accountActiveIndexKey, "611").Result()
	require.NoError(t, err)
	require.Greater(t, int64(score), now)

	require.NoError(t, cache.DecrementAccountWaitCount(ctx, 611))
	_, err = rdb.ZScore(ctx, accountActiveIndexKey, "611").Result()
	require.ErrorIs(t, err, redis.Nil)

	// User slot acquire/release
	ok, err = cache.AcquireUserSlot(ctx, 612, 2, "req-612")
	require.NoError(t, err)
	require.True(t, ok)
	_, err = rdb.ZScore(ctx, userActiveIndexKey, "612").Result()
	require.NoError(t, err)

	require.NoError(t, cache.ReleaseUserSlot(ctx, 612, "req-612"))
	_, err = rdb.ZScore(ctx, userActiveIndexKey, "612").Result()
	require.ErrorIs(t, err, redis.Nil)

	// User wait increment/decrement
	ok, err = cache.IncrementWaitCount(ctx, 613, 2)
	require.NoError(t, err)
	require.True(t, ok)
	_, err = rdb.ZScore(ctx, userActiveIndexKey, "613").Result()
	require.NoError(t, err)

	require.NoError(t, cache.DecrementWaitCount(ctx, 613))
	_, err = rdb.ZScore(ctx, userActiveIndexKey, "613").Result()
	require.ErrorIs(t, err, redis.Nil)

	// Single-account CleanupExpiredAccountSlots also reconciles active index
	expiredTime := now - int64(cache.slotTTLSeconds) - 10
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(614), redis.Z{Score: float64(expiredTime), Member: "old-614"}).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now + 60), Member: "614"}).Err())
	require.NoError(t, cache.CleanupExpiredAccountSlots(ctx, 614))
	exists, err := rdb.Exists(ctx, accountSlotKey(614)).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, exists)
	_, err = rdb.ZScore(ctx, accountActiveIndexKey, "614").Result()
	require.ErrorIs(t, err, redis.Nil)
}

func TestConcurrencyCache_CleanupExpiredAccountSlotKeys_ReconcilesAccountAndUserIndexes(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)
	expiredTime := now - int64(cache.slotTTLSeconds) - 10

	accountKeyWithFresh := accountSlotKey(301)
	accountKeyExpiredOnly := accountSlotKey(302)
	unindexedAccountKey := accountSlotKey(304)
	userKeyWithFresh := userSlotKey(401)
	userKeyExpiredOnly := userSlotKey(402)

	require.NoError(t, rdb.ZAdd(ctx, accountKeyWithFresh,
		redis.Z{Score: float64(expiredTime), Member: "expired"},
		redis.Z{Score: float64(now), Member: "fresh"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountKeyExpiredOnly,
		redis.Z{Score: float64(expiredTime), Member: "expired-only"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, unindexedAccountKey,
		redis.Z{Score: float64(expiredTime), Member: "unindexed-expired"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey,
		redis.Z{Score: float64(now), Member: "301"},
		redis.Z{Score: float64(now), Member: "302"},
		redis.Z{Score: float64(now), Member: "invalid-account"},
	).Err())

	require.NoError(t, rdb.ZAdd(ctx, userKeyWithFresh,
		redis.Z{Score: float64(now), Member: "fresh-user"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, userKeyExpiredOnly,
		redis.Z{Score: float64(expiredTime), Member: "expired-user"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, userActiveIndexKey,
		redis.Z{Score: float64(now - 5), Member: "401"},
		redis.Z{Score: float64(now - 5), Member: "402"},
		redis.Z{Score: float64(now - 5), Member: "not-a-user-id"},
	).Err())

	require.NoError(t, cache.CleanupExpiredAccountSlotKeys(ctx))

	// Account 301 keeps fresh slot and gets rescheduled
	accountMembers, err := rdb.ZRange(ctx, accountKeyWithFresh, 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"fresh"}, accountMembers)
	score, err := rdb.ZScore(ctx, accountActiveIndexKey, "301").Result()
	require.NoError(t, err)
	require.Greater(t, int64(score), now)

	// Account 302 emptied & removed from index; invalid member removed
	exists, err := rdb.Exists(ctx, accountKeyExpiredOnly).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, exists)
	_, err = rdb.ZScore(ctx, accountActiveIndexKey, "302").Result()
	require.ErrorIs(t, err, redis.Nil)
	_, err = rdb.ZScore(ctx, accountActiveIndexKey, "invalid-account").Result()
	require.ErrorIs(t, err, redis.Nil)

	// Unindexed account key untouched (no SCAN)
	unindexedMembers, err := rdb.ZRange(ctx, unindexedAccountKey, 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"unindexed-expired"}, unindexedMembers)

	// User 401 rescheduled; 402 and invalid user member reaped
	userScore, err := rdb.ZScore(ctx, userActiveIndexKey, "401").Result()
	require.NoError(t, err)
	require.Greater(t, int64(userScore), now)
	exists, err = rdb.Exists(ctx, userKeyExpiredOnly).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, exists)
	_, err = rdb.ZScore(ctx, userActiveIndexKey, "402").Result()
	require.ErrorIs(t, err, redis.Nil)
	_, err = rdb.ZScore(ctx, userActiveIndexKey, "not-a-user-id").Result()
	require.ErrorIs(t, err, redis.Nil)
}

func TestConcurrencyCache_CleanupExpiredAccountSlotKeys_RespectsBatchCap(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	total := activeIndexCleanupBatchSize + 5
	members := make([]redis.Z, 0, total)
	for i := 1; i <= total; i++ {
		members = append(members, redis.Z{
			Score:  float64(now - 10),
			Member: strconv.Itoa(i),
		})
	}
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, members...).Err())

	// First pass processes at most activeIndexCleanupBatchSize members.
	require.NoError(t, cache.CleanupExpiredAccountSlotKeys(ctx))
	remaining, err := rdb.ZCard(ctx, accountActiveIndexKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 5, remaining)

	// Second pass clears the remainder.
	require.NoError(t, cache.CleanupExpiredAccountSlotKeys(ctx))
	remaining, err = rdb.ZCard(ctx, accountActiveIndexKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, remaining)
}

func TestConcurrencyCache_CleanupStaleProcessSlots_ExpiredIndexMembersAndLegacySweepOnce(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	// Unindexed legacy wait keys
	legacyAccWait := accountWaitKey(2901)
	legacyUserWait := waitQueueKey(2902)
	require.NoError(t, rdb.Set(ctx, legacyAccWait, 5, time.Minute).Err())
	require.NoError(t, rdb.Set(ctx, legacyUserWait, 3, time.Minute).Err())

	// Expired-score index members (simulating crashed process after long downtime)
	require.NoError(t, rdb.ZAdd(ctx, accountSlotKey(3901),
		redis.Z{Score: float64(now), Member: "oldproc-1"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, userSlotKey(3902),
		redis.Z{Score: float64(now), Member: "oldproc-2"},
		redis.Z{Score: float64(now), Member: "keep-2"},
	).Err())
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey, redis.Z{Score: float64(now - 100), Member: "3901"}).Err())
	require.NoError(t, rdb.ZAdd(ctx, userActiveIndexKey, redis.Z{Score: float64(now - 100), Member: "3902"}).Err())

	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "keep-"))

	// Legacy wait keys swept & marker set
	_, err = rdb.Get(ctx, legacyAccWait).Result()
	require.ErrorIs(t, err, redis.Nil)
	_, err = rdb.Get(ctx, legacyUserWait).Result()
	require.ErrorIs(t, err, redis.Nil)
	exists, err := rdb.Exists(ctx, legacyWaitSweepMarkerKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 1, exists)

	// Expired-score account 3901 emptied & removed from index
	exists, err = rdb.Exists(ctx, accountSlotKey(3901)).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, exists)
	_, err = rdb.ZScore(ctx, accountActiveIndexKey, "3901").Result()
	require.ErrorIs(t, err, redis.Nil)

	// Expired-score user 3902 keeps active-prefix member and refreshes index score
	userMembers, err := rdb.ZRange(ctx, userSlotKey(3902), 0, -1).Result()
	require.NoError(t, err)
	require.Equal(t, []string{"keep-2"}, userMembers)
	userScore, err := rdb.ZScore(ctx, userActiveIndexKey, "3902").Result()
	require.NoError(t, err)
	require.Greater(t, int64(userScore), now)

	// Second run: marker exists, unindexed wait key is untouched
	require.NoError(t, rdb.Set(ctx, legacyAccWait, 7, time.Minute).Err())
	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "keep-"))
	val, err := rdb.Get(ctx, legacyAccWait).Int()
	require.NoError(t, err)
	require.Equal(t, 7, val)
}

func TestConcurrencyCache_CleanupStaleProcessSlots_SweepFailureDoesNotWriteMarker(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	var failDel atomic.Bool
	failDel.Store(true)
	rdb.AddHook(&failRedisCmdHook{
		failFn: func(cmd redis.Cmder) error {
			if failDel.Load() && strings.EqualFold(cmd.Name(), "del") {
				return errors.New("injected del error")
			}
			return nil
		},
	})

	legacyAccWait := accountWaitKey(4901)
	require.NoError(t, rdb.Set(ctx, legacyAccWait, 4, time.Minute).Err())

	err := cache.CleanupStaleProcessSlots(ctx, "keep-")
	require.Error(t, err)
	require.Contains(t, err.Error(), "delete legacy wait keys")

	// Marker must NOT be written when sweep fails.
	exists, err := rdb.Exists(ctx, legacyWaitSweepMarkerKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, exists)

	// Retry after transient failure clears succeeds and writes marker.
	failDel.Store(false)
	require.NoError(t, cache.CleanupStaleProcessSlots(ctx, "keep-"))

	_, err = rdb.Get(ctx, legacyAccWait).Result()
	require.ErrorIs(t, err, redis.Nil)
	exists, err = rdb.Exists(ctx, legacyWaitSweepMarkerKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 1, exists)
}

func TestConcurrencyCache_ActiveIndexMaintenanceErrorIsBestEffort(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	rdb.AddHook(&failRedisCmdHook{
		failFn: func(cmd redis.Cmder) error {
			args := cmd.Args()
			if len(args) >= 2 {
				key := fmt.Sprint(args[1])
				if key == accountActiveIndexKey || key == userActiveIndexKey {
					return errors.New("injected active index error")
				}
			}
			return nil
		},
	})

	ok, err := cache.AcquireAccountSlot(ctx, 801, 2, "req-801")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.ReleaseAccountSlot(ctx, 801, "req-801"))

	ok, err = cache.IncrementAccountWaitCount(ctx, 801, 2)
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.DecrementAccountWaitCount(ctx, 801))

	ok, err = cache.AcquireUserSlot(ctx, 802, 2, "req-802")
	require.NoError(t, err)
	require.True(t, ok)
	require.NoError(t, cache.ReleaseUserSlot(ctx, 802, "req-802"))
}

type recordRedisZRangeHook struct {
	mu   sync.Mutex
	cmds [][]string
}

func (h *recordRedisZRangeHook) DialHook(next redis.DialHook) redis.DialHook { return next }

func (h *recordRedisZRangeHook) recordCmd(cmd redis.Cmder) {
	rawArgs := cmd.Args()
	args := make([]string, len(rawArgs))
	for i, a := range rawArgs {
		args[i] = strings.ToLower(fmt.Sprint(a))
	}
	h.mu.Lock()
	h.cmds = append(h.cmds, args)
	h.mu.Unlock()
}

func (h *recordRedisZRangeHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		h.recordCmd(cmd)
		return next(ctx, cmd)
	}
}

func (h *recordRedisZRangeHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		for _, cmd := range cmds {
			h.recordCmd(cmd)
		}
		return next(ctx, cmds)
	}
}

func (h *recordRedisZRangeHook) reset() {
	h.mu.Lock()
	h.cmds = nil
	h.mu.Unlock()
}

func (h *recordRedisZRangeHook) snapshot() [][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([][]string, len(h.cmds))
	for i, c := range h.cmds {
		cp := make([]string, len(c))
		copy(cp, c)
		out[i] = cp
	}
	return out
}

func requireZRangeArgsScoreCmd(t *testing.T, cmds [][]string, expectedKey string, minStop, maxStop, expectedCount int64) {
	t.Helper()
	wantKey := strings.ToLower(expectedKey)
	wantCount := strconv.FormatInt(expectedCount, 10)
	zrangeCmds := make([][]string, 0)
	matched := false
	for _, args := range cmds {
		if len(args) == 0 || !strings.HasPrefix(args[0], "zrange") {
			continue
		}
		zrangeCmds = append(zrangeCmds, args)
		require.Equal(t, "zrange", args[0], "expected modern ZRANGE command via ZRangeArgs")
		if len(args) >= 8 &&
			args[1] == wantKey &&
			args[2] == "-inf" &&
			args[4] == "byscore" &&
			args[5] == "limit" &&
			args[6] == "0" &&
			args[7] == wantCount {
			require.NotContains(t, args[3], "inf", "Stop upper bound must be finite timestamp, got %q", args[3])
			stop, err := strconv.ParseInt(args[3], 10, 64)
			require.NoError(t, err, "Stop upper bound %q must be a valid base-10 integer timestamp", args[3])
			require.GreaterOrEqual(t, stop, minStop, "Stop upper bound %d must be >= %d", stop, minStop)
			require.LessOrEqual(t, stop, maxStop, "Stop upper bound %d must be <= %d", stop, maxStop)
			matched = true
		}
	}
	require.NotEmpty(t, zrangeCmds, "expected at least one zrange command")
	require.True(t, matched, "expected ZRANGE %s -inf [%d..%d] BYSCORE LIMIT 0 %s, got %v", expectedKey, minStop, maxStop, wantCount, zrangeCmds)
}

func requireRedisCmdArg(t *testing.T, cmds [][]string, expectedArg string) {
	t.Helper()
	want := strings.ToLower(expectedArg)
	for _, args := range cmds {
		for _, a := range args {
			if a == want {
				return
			}
		}
	}
	require.Failf(t, "expected Redis command argument not observed", "expected arg %q in recorded commands", expectedArg)
}

func requireNoRedisCmdArg(t *testing.T, cmds [][]string, forbiddenArg string) {
	t.Helper()
	forbidden := strings.ToLower(forbiddenArg)
	for _, args := range cmds {
		for _, a := range args {
			require.NotEqual(t, forbidden, a, "unexpected Redis command touched forbidden arg %q: %v", forbiddenArg, args)
		}
	}
}

func TestConcurrencyCache_ReconcileExpiredIndexCandidates_UsesZRangeArgsAndSkipsFutureMembers(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newConcurrencyIndexTestCache(t, 15, 900)

	hook := &recordRedisZRangeHook{}
	rdb.AddHook(hook)

	now, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	futureScore := float64(now + 300)
	require.NoError(t, rdb.ZAdd(ctx, accountActiveIndexKey,
		redis.Z{Score: float64(now - 5), Member: "5101"},
		redis.Z{Score: futureScore, Member: "5102"},
	).Err())

	beforeNow, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)
	hook.reset()
	require.NoError(t, cache.reconcileExpiredIndexCandidates(ctx, accountSlotIndex))
	cmds := hook.snapshot()
	afterNow, err := cache.redisUnixSeconds(ctx)
	require.NoError(t, err)

	requireZRangeArgsScoreCmd(t, cmds, accountActiveIndexKey, beforeNow, afterNow, activeIndexCleanupBatchSize)
	requireRedisCmdArg(t, cmds, accountSlotKey(5101))
	requireNoRedisCmdArg(t, cmds, accountSlotKey(5102))
	requireNoRedisCmdArg(t, cmds, "5102")

	_, err = rdb.ZScore(ctx, accountActiveIndexKey, "5101").Result()
	require.ErrorIs(t, err, redis.Nil, "expired empty member must be removed")

	gotFutureScore, err := rdb.ZScore(ctx, accountActiveIndexKey, "5102").Result()
	require.NoError(t, err)
	require.Equal(t, futureScore, gotFutureScore, "future-score member must remain untouched")
}
