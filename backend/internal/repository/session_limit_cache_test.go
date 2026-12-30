package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestSessionLimitCache_LuaTimeScriptsAndLifecycle(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	now := time.Now().UTC().Truncate(time.Second)
	mr.SetTime(now)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewSessionLimitCache(rdb, 5)
	idleTimeout := 2 * time.Minute

	allowed, err := cache.RegisterSession(ctx, 101, "sess-1", 2, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, err = cache.RegisterSession(ctx, 101, "sess-2", 2, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	// Reached maxSessions=2 -> reject new session, allow existing session refresh.
	allowed, err = cache.RegisterSession(ctx, 101, "sess-3", 2, idleTimeout)
	require.NoError(t, err)
	require.False(t, allowed)

	allowed, err = cache.RegisterSession(ctx, 101, "sess-1", 2, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	active, err := cache.IsSessionActive(ctx, 101, "sess-1")
	require.NoError(t, err)
	require.True(t, active)

	count, err := cache.GetActiveSessionCount(ctx, 101)
	require.NoError(t, err)
	require.Equal(t, 2, count)

	// Advance past idleTimeout=2m for sess-2, refresh sess-1 before expiry.
	now = now.Add(90 * time.Second)
	mr.SetTime(now)
	mr.FastForward(90 * time.Second)
	require.NoError(t, cache.RefreshSession(ctx, 101, "sess-1", idleTimeout))
	now = now.Add(45 * time.Second)
	mr.SetTime(now)
	mr.FastForward(45 * time.Second)

	counts, err := cache.GetActiveSessionCountBatch(ctx, []int64{101}, map[int64]time.Duration{101: idleTimeout})
	require.NoError(t, err)
	require.Equal(t, 1, counts[101])

	// Advance past default 5m timeout -> sess-1 becomes inactive.
	now = now.Add(6 * time.Minute)
	mr.SetTime(now)
	mr.FastForward(6 * time.Minute)
	active, err = cache.IsSessionActive(ctx, 101, "sess-1")
	require.NoError(t, err)
	require.False(t, active)
}

func TestSessionLimitCache_UnregisterSession_FreesSlotForNewSession(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewSessionLimitCache(rdb, 5)
	const accountID = int64(201)
	idleTimeout := 5 * time.Minute

	allowed, err := cache.RegisterSession(ctx, accountID, "session-A", 1, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, err = cache.RegisterSession(ctx, accountID, "session-B", 1, idleTimeout)
	require.NoError(t, err)
	require.False(t, allowed)

	require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-A"))

	allowed, err = cache.RegisterSession(ctx, accountID, "session-B", 1, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)

	count, err := cache.GetActiveSessionCount(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

func TestSessionLimitCache_UnregisterSession_IdempotentAndIsolated(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewSessionLimitCache(rdb, 5)
	const accountID = int64(202)
	idleTimeout := 5 * time.Minute

	require.NoError(t, cache.UnregisterSession(ctx, accountID, "missing"))
	require.NoError(t, cache.UnregisterSession(ctx, accountID, "missing"))
	require.NoError(t, cache.UnregisterSession(ctx, accountID, ""))

	for _, sid := range []string{"session-A", "session-B"} {
		allowed, err := cache.RegisterSession(ctx, accountID, sid, 2, idleTimeout)
		require.NoError(t, err)
		require.True(t, allowed)
	}

	require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-A"))

	active, err := cache.IsSessionActive(ctx, accountID, "session-A")
	require.NoError(t, err)
	require.False(t, active)

	active, err = cache.IsSessionActive(ctx, accountID, "session-B")
	require.NoError(t, err)
	require.True(t, active)
}

func TestSessionLimitCache_ConfirmedSessionNotRemovedBySubsequentFailedRequest(t *testing.T) {
	ctx := context.Background()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := NewSessionLimitCache(rdb, 5)
	const accountID = int64(203)
	idleTimeout := 5 * time.Minute

	// 请求 A 首次登记并成功确认会话 S
	allowed, leased, err := cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)
	require.True(t, leased)
	require.NoError(t, cache.ConfirmSession(ctx, accountID, "session-S"))

	// 后续请求 B 复用已确认会话 S：不获取待确认租约
	allowed, leased, err = cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
	require.NoError(t, err)
	require.True(t, allowed)
	require.False(t, leased, "复用已确认会话不得获取可删除租约")

	// 即使误调用 UnregisterSession，已确认会话 S 仍必须保留
	require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-S"))
	active, err := cache.IsSessionActive(ctx, accountID, "session-S")
	require.NoError(t, err)
	require.True(t, active, "已成功会话 S 再次请求失败后原有会话仍须存在")

	count, err := cache.GetActiveSessionCount(ctx, accountID)
	require.NoError(t, err)
	require.Equal(t, 1, count)

	// max_sessions=1 依然阻止新会话挤占
	allowed, leased, err = cache.RegisterSessionLease(ctx, accountID, "session-other", 1, idleTimeout)
	require.NoError(t, err)
	require.False(t, allowed)
	require.False(t, leased)
}

func TestSessionLimitCache_ConcurrentSessionOneFailsOneSucceedsPreservesSession(t *testing.T) {
	ctx := context.Background()
	idleTimeout := 5 * time.Minute

	t.Run("second_fails_while_first_inflight_then_first_confirms", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		cache := NewSessionLimitCache(rdb, 5)
		const accountID = int64(204)

		allowedA, leasedA, err := cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
		require.NoError(t, err)
		require.True(t, allowedA && leasedA)

		allowedB, leasedB, err := cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
		require.NoError(t, err)
		require.True(t, allowedB && leasedB)

		// B 失败释放一次计数（2 -> 1），A 仍在运行中，会话不得被删除
		require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-S"))
		active, err := cache.IsSessionActive(ctx, accountID, "session-S")
		require.NoError(t, err)
		require.True(t, active)

		// A 成功确认后会话永久保留直至空闲超时
		require.NoError(t, cache.ConfirmSession(ctx, accountID, "session-S"))
		active, err = cache.IsSessionActive(ctx, accountID, "session-S")
		require.NoError(t, err)
		require.True(t, active)
	})

	t.Run("first_confirms_then_second_fails", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		cache := NewSessionLimitCache(rdb, 5)
		const accountID = int64(205)

		allowedA, leasedA, err := cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
		require.NoError(t, err)
		require.True(t, allowedA && leasedA)

		allowedB, leasedB, err := cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
		require.NoError(t, err)
		require.True(t, allowedB && leasedB)

		// A 先成功确认，随后 B 失败释放 -> 不得删除已确认会话
		require.NoError(t, cache.ConfirmSession(ctx, accountID, "session-S"))
		require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-S"))

		active, err := cache.IsSessionActive(ctx, accountID, "session-S")
		require.NoError(t, err)
		require.True(t, active)
	})

	t.Run("both_concurrent_requests_fail_frees_slot", func(t *testing.T) {
		mr := miniredis.RunT(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		cache := NewSessionLimitCache(rdb, 5)
		const accountID = int64(206)

		_, _, err := cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
		require.NoError(t, err)
		_, _, err = cache.RegisterSessionLease(ctx, accountID, "session-S", 1, idleTimeout)
		require.NoError(t, err)

		// 第一次释放后仍在途
		require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-S"))
		active, err := cache.IsSessionActive(ctx, accountID, "session-S")
		require.NoError(t, err)
		require.True(t, active)

		// 第二次释放归零，会话释放，新会话可进入
		require.NoError(t, cache.UnregisterSession(ctx, accountID, "session-S"))
		active, err = cache.IsSessionActive(ctx, accountID, "session-S")
		require.NoError(t, err)
		require.False(t, active)

		allowedNew, leasedNew, err := cache.RegisterSessionLease(ctx, accountID, "session-new", 1, idleTimeout)
		require.NoError(t, err)
		require.True(t, allowedNew && leasedNew)
	})
}
