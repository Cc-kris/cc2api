package repository

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func newUMQUnitTestCache(t *testing.T) (*userMsgQueueCache, *miniredis.Miniredis, *redis.Client) {
	t.Helper()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache, ok := NewUserMsgQueueCache(rdb).(*userMsgQueueCache)
	require.True(t, ok)
	return cache, mr, rdb
}

func TestUserMsgQueueCache_AcquireReleaseAndIndexLifecycle(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newUMQUnitTestCache(t)

	nowMs, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)

	acquired, err := cache.AcquireLock(ctx, 701, "req-701", 10_000)
	require.NoError(t, err)
	require.True(t, acquired)

	score, err := rdb.ZScore(ctx, umqLockIndexKey, "701").Result()
	require.NoError(t, err)
	require.Greater(t, int64(score), nowMs)

	// Re-acquire with same requestID succeeds and keeps index updated.
	reacquired, err := cache.AcquireLock(ctx, 701, "req-701", 20_000)
	require.NoError(t, err)
	require.True(t, reacquired)

	// Wrong requestID release is a no-op and must not remove index.
	released, err := cache.ReleaseLock(ctx, 701, "other-req")
	require.NoError(t, err)
	require.False(t, released)
	_, err = rdb.ZScore(ctx, umqLockIndexKey, "701").Result()
	require.NoError(t, err)

	// Matching requestID releases lock, records last completed timestamp, and removes index.
	released, err = cache.ReleaseLock(ctx, 701, "req-701")
	require.NoError(t, err)
	require.True(t, released)
	_, err = rdb.ZScore(ctx, umqLockIndexKey, "701").Result()
	require.ErrorIs(t, err, redis.Nil)

	lastMs, err := cache.GetLastCompletedMs(ctx, 701)
	require.NoError(t, err)
	require.GreaterOrEqual(t, lastMs, nowMs)
}

func TestUserMsgQueueCache_ReconcileExpiredLockCandidates_States(t *testing.T) {
	ctx := context.Background()
	cache, mr, rdb := newUMQUnitTestCache(t)
	now := time.Now().UTC().Truncate(time.Second)
	mr.SetTime(now)

	// 702: naturally expired lock -> index removed, cleaned=0
	acquired, err := cache.AcquireLock(ctx, 702, "req-702", 500)
	require.NoError(t, err)
	require.True(t, acquired)
	now = now.Add(time.Second)
	mr.SetTime(now)
	mr.FastForward(time.Second)

	cleaned, err := cache.ReconcileExpiredLockCandidates(ctx, 1000)
	require.NoError(t, err)
	require.Equal(t, 0, cleaned)
	_, err = rdb.ZScore(ctx, umqLockIndexKey, "702").Result()
	require.ErrorIs(t, err, redis.Nil)

	// 703: still live lock with stale index score -> rescheduled, lock untouched
	nowMs, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)
	require.NoError(t, rdb.Set(ctx, umqLockKey(703), "req-703", time.Minute).Err())
	require.NoError(t, rdb.ZAdd(ctx, umqLockIndexKey, redis.Z{Score: float64(nowMs - 1), Member: "703"}).Err())

	// 704: anomalous no-TTL lock -> atomically deleted, cleaned=1, index removed
	require.NoError(t, rdb.Set(ctx, umqLockKey(704), "req-704", 0).Err())
	require.NoError(t, rdb.ZAdd(ctx, umqLockIndexKey, redis.Z{Score: float64(nowMs), Member: "704"}).Err())

	// invalid member -> removed, cleaned unchanged
	require.NoError(t, rdb.ZAdd(ctx, umqLockIndexKey, redis.Z{Score: float64(nowMs), Member: "not-an-id"}).Err())

	cleaned, err = cache.ReconcileExpiredLockCandidates(ctx, 1000)
	require.NoError(t, err)
	require.Equal(t, 1, cleaned)

	score, err := rdb.ZScore(ctx, umqLockIndexKey, "703").Result()
	require.NoError(t, err)
	require.Greater(t, int64(score), nowMs)
	exists, err := rdb.Exists(ctx, umqLockKey(703)).Result()
	require.NoError(t, err)
	require.EqualValues(t, 1, exists)

	exists, err = rdb.Exists(ctx, umqLockKey(704)).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, exists)
	_, err = rdb.ZScore(ctx, umqLockIndexKey, "704").Result()
	require.ErrorIs(t, err, redis.Nil)
	_, err = rdb.ZScore(ctx, umqLockIndexKey, "not-an-id").Result()
	require.ErrorIs(t, err, redis.Nil)
}

func TestUserMsgQueueCache_AcquireLockBusyPath_SelfHealsLiveAndNoTTLLocks(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newUMQUnitTestCache(t)

	// Case 1: unindexed live lock (e.g. lost index due to release/new-acquire race)
	nowMs, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)
	require.NoError(t, rdb.Set(ctx, umqLockKey(705), "holder-705", time.Minute).Err())

	acquired, err := cache.AcquireLock(ctx, 705, "contender-705", 10_000)
	require.NoError(t, err)
	require.False(t, acquired)

	score, err := rdb.ZScore(ctx, umqLockIndexKey, "705").Result()
	require.NoError(t, err)
	require.Greater(t, int64(score), nowMs)
	val, err := rdb.Get(ctx, umqLockKey(705)).Result()
	require.NoError(t, err)
	require.Equal(t, "holder-705", val)

	// Case 2: unindexed anomalous PTTL == -1 lock -> busy acquire inserts expired candidate -> reconcile deletes it
	require.NoError(t, rdb.Set(ctx, umqLockKey(706), "holder-706", 0).Err())

	acquired, err = cache.AcquireLock(ctx, 706, "contender-706", 10_000)
	require.NoError(t, err)
	require.False(t, acquired)

	afterMs, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)
	score, err = rdb.ZScore(ctx, umqLockIndexKey, "706").Result()
	require.NoError(t, err)
	require.LessOrEqual(t, int64(score), afterMs)

	cleaned, err := cache.ReconcileExpiredLockCandidates(ctx, 1000)
	require.NoError(t, err)
	require.Equal(t, 1, cleaned)

	exists, err := rdb.Exists(ctx, umqLockKey(706)).Result()
	require.NoError(t, err)
	require.EqualValues(t, 0, exists)
	_, err = rdb.ZScore(ctx, umqLockIndexKey, "706").Result()
	require.ErrorIs(t, err, redis.Nil)

	// Queue is now unblocked.
	acquired, err = cache.AcquireLock(ctx, 706, "contender-706-retry", 10_000)
	require.NoError(t, err)
	require.True(t, acquired)
}

func TestUserMsgQueueCache_IndexMaintenanceErrorDoesNotOverridePrimaryResult(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newUMQUnitTestCache(t)

	rdb.AddHook(&failRedisCmdHook{
		failFn: func(cmd redis.Cmder) error {
			args := cmd.Args()
			if len(args) >= 2 && fmt.Sprint(args[1]) == umqLockIndexKey {
				return errors.New("injected umq index error")
			}
			return nil
		},
	})

	acquired, err := cache.AcquireLock(ctx, 707, "req-707", 10_000)
	require.NoError(t, err)
	require.True(t, acquired)

	busy, err := cache.AcquireLock(ctx, 707, "contender-707", 10_000)
	require.NoError(t, err)
	require.False(t, busy)

	released, err := cache.ReleaseLock(ctx, 707, "req-707")
	require.NoError(t, err)
	require.True(t, released)
}

func TestUserMsgQueueCache_ReconcileRespectsMaxCount(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newUMQUnitTestCache(t)

	nowMs, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)

	for i := 1; i <= 5; i++ {
		require.NoError(t, rdb.ZAdd(ctx, umqLockIndexKey, redis.Z{
			Score:  float64(nowMs - 10),
			Member: strconv.Itoa(i),
		}).Err())
	}

	cleaned, err := cache.ReconcileExpiredLockCandidates(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, 0, cleaned)

	remaining, err := rdb.ZCard(ctx, umqLockIndexKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 3, remaining)
}

func TestUserMsgQueueCache_ReconcileExpiredLockCandidates_UsesZRangeArgsAndSkipsFutureMembers(t *testing.T) {
	ctx := context.Background()
	cache, _, rdb := newUMQUnitTestCache(t)

	hook := &recordRedisZRangeHook{}
	rdb.AddHook(hook)

	nowMs, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)

	futureScore := float64(nowMs + 60_000)
	require.NoError(t, rdb.ZAdd(ctx, umqLockIndexKey,
		redis.Z{Score: float64(nowMs - 30), Member: "901"},
		redis.Z{Score: float64(nowMs - 20), Member: "902"},
		redis.Z{Score: float64(nowMs - 10), Member: "903"},
		redis.Z{Score: futureScore, Member: "999"},
	).Err())

	beforePass1Ms, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)
	hook.reset()
	cleaned, err := cache.ReconcileExpiredLockCandidates(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, 0, cleaned)
	pass1Cmds := hook.snapshot()
	afterPass1Ms, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)

	requireZRangeArgsScoreCmd(t, pass1Cmds, umqLockIndexKey, beforePass1Ms, afterPass1Ms, 2)
	requireRedisCmdArg(t, pass1Cmds, umqLockKey(901))
	requireNoRedisCmdArg(t, pass1Cmds, umqLockKey(999))
	requireNoRedisCmdArg(t, pass1Cmds, "999")

	remaining, err := rdb.ZCard(ctx, umqLockIndexKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 2, remaining)

	gotFutureScore, err := rdb.ZScore(ctx, umqLockIndexKey, "999").Result()
	require.NoError(t, err)
	require.Equal(t, futureScore, gotFutureScore, "future-score lock member must remain untouched")

	// Second pass clears the last expired candidate and keeps only the future member
	// without issuing any reconcile command for the future-score lock.
	beforePass2Ms, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)
	hook.reset()
	cleaned, err = cache.ReconcileExpiredLockCandidates(ctx, 2)
	require.NoError(t, err)
	require.Equal(t, 0, cleaned)
	pass2Cmds := hook.snapshot()
	afterPass2Ms, err := cache.GetCurrentTimeMs(ctx)
	require.NoError(t, err)

	requireZRangeArgsScoreCmd(t, pass2Cmds, umqLockIndexKey, beforePass2Ms, afterPass2Ms, 2)
	requireRedisCmdArg(t, pass2Cmds, umqLockKey(903))
	requireNoRedisCmdArg(t, pass2Cmds, umqLockKey(999))
	requireNoRedisCmdArg(t, pass2Cmds, "999")

	remaining, err = rdb.ZCard(ctx, umqLockIndexKey).Result()
	require.NoError(t, err)
	require.EqualValues(t, 1, remaining)
	gotFutureScore, err = rdb.ZScore(ctx, umqLockIndexKey, "999").Result()
	require.NoError(t, err)
	require.Equal(t, futureScore, gotFutureScore)
}
