package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestOpenAIWSStateStore_BindGetDeleteResponseAccount(t *testing.T) {
	cache := &stubGatewayCache{}
	store := NewOpenAIWSStateStore(cache)
	ctx := context.Background()
	groupID := int64(7)

	require.NoError(t, store.BindResponseAccount(ctx, groupID, "resp_abc", 101, time.Minute))

	accountID, err := store.GetResponseAccount(ctx, groupID, "resp_abc")
	require.NoError(t, err)
	require.Equal(t, int64(101), accountID)

	require.NoError(t, store.DeleteResponseAccount(ctx, groupID, "resp_abc"))
	accountID, err = store.GetResponseAccount(ctx, groupID, "resp_abc")
	require.NoError(t, err)
	require.Zero(t, accountID)
}

func TestOpenAIWSStateStore_ResponseConnTTL(t *testing.T) {
	store := NewOpenAIWSStateStore(nil)
	store.BindResponseConn("resp_conn", "conn_1", 30*time.Millisecond)

	connID, ok := store.GetResponseConn("resp_conn")
	require.True(t, ok)
	require.Equal(t, "conn_1", connID)

	time.Sleep(60 * time.Millisecond)
	_, ok = store.GetResponseConn("resp_conn")
	require.False(t, ok)
}

func TestOpenAIWSStateStore_SessionTurnStateTTL(t *testing.T) {
	store := NewOpenAIWSStateStore(nil)
	store.BindSessionTurnState(9, "session_hash_1", "turn_state_1", 30*time.Millisecond)

	state, ok := store.GetSessionTurnState(9, "session_hash_1")
	require.True(t, ok)
	require.Equal(t, "turn_state_1", state)

	// group 隔离
	_, ok = store.GetSessionTurnState(10, "session_hash_1")
	require.False(t, ok)

	time.Sleep(60 * time.Millisecond)
	_, ok = store.GetSessionTurnState(9, "session_hash_1")
	require.False(t, ok)
}

func TestOpenAIWSStateStore_SessionConnTTL(t *testing.T) {
	store := NewOpenAIWSStateStore(nil)
	store.BindSessionConn(9, "session_hash_conn_1", "conn_1", 30*time.Millisecond)

	connID, ok := store.GetSessionConn(9, "session_hash_conn_1")
	require.True(t, ok)
	require.Equal(t, "conn_1", connID)

	// group 隔离
	_, ok = store.GetSessionConn(10, "session_hash_conn_1")
	require.False(t, ok)

	time.Sleep(60 * time.Millisecond)
	_, ok = store.GetSessionConn(9, "session_hash_conn_1")
	require.False(t, ok)
}

func TestOpenAIWSStateStore_GetResponseAccount_NoStaleAfterCacheMiss(t *testing.T) {
	cache := &stubGatewayCache{sessionBindings: map[string]int64{}}
	store := NewOpenAIWSStateStore(cache)
	ctx := context.Background()
	groupID := int64(17)
	responseID := "resp_cache_stale"
	cacheKey := openAIWSResponseAccountCacheKey(responseID)

	cache.sessionBindings[cacheKey] = 501
	accountID, err := store.GetResponseAccount(ctx, groupID, responseID)
	require.NoError(t, err)
	require.Equal(t, int64(501), accountID)

	delete(cache.sessionBindings, cacheKey)
	accountID, err = store.GetResponseAccount(ctx, groupID, responseID)
	require.NoError(t, err)
	require.Zero(t, accountID, "上游缓存失效后不应继续命中本地陈旧映射")
}

func TestOpenAIWSStateStore_MaybeCleanupRemovesExpiredIncrementally(t *testing.T) {
	raw := NewOpenAIWSStateStore(nil)
	store, ok := raw.(*defaultOpenAIWSStateStore)
	require.True(t, ok)

	expiredAt := time.Now().Add(-time.Minute)
	total := 2048
	store.responseToConnMu.Lock()
	for i := 0; i < total; i++ {
		store.responseToConn[fmt.Sprintf("resp_%d", i)] = openAIWSConnBinding{
			connID:    "conn_incremental",
			expiresAt: expiredAt,
		}
	}
	store.responseToConnMu.Unlock()

	store.lastCleanupUnixNano.Store(time.Now().Add(-2 * openAIWSStateStoreCleanupInterval).UnixNano())
	store.maybeCleanup()

	store.responseToConnMu.RLock()
	remainingAfterFirst := len(store.responseToConn)
	store.responseToConnMu.RUnlock()
	require.Less(t, remainingAfterFirst, total, "单轮 cleanup 应至少有进展")
	require.Greater(t, remainingAfterFirst, 0, "增量清理不要求单轮清空全部键")

	for i := 0; i < 8; i++ {
		store.lastCleanupUnixNano.Store(time.Now().Add(-2 * openAIWSStateStoreCleanupInterval).UnixNano())
		store.maybeCleanup()
	}

	store.responseToConnMu.RLock()
	remaining := len(store.responseToConn)
	store.responseToConnMu.RUnlock()
	require.Zero(t, remaining, "多轮 cleanup 后应逐步清空全部过期键")
}

func TestEnsureBindingCapacity_EvictsOneWhenMapIsFull(t *testing.T) {
	bindings := map[string]int{
		"a": 1,
		"b": 2,
	}

	ensureBindingCapacity(bindings, "c", 2)
	bindings["c"] = 3

	require.Len(t, bindings, 2)
	require.Equal(t, 3, bindings["c"])
}

func TestEnsureBindingCapacity_DoesNotEvictWhenUpdatingExistingKey(t *testing.T) {
	bindings := map[string]int{
		"a": 1,
		"b": 2,
	}

	ensureBindingCapacity(bindings, "a", 2)
	bindings["a"] = 9

	require.Len(t, bindings, 2)
	require.Equal(t, 9, bindings["a"])
}

type openAIWSStateStoreTimeoutProbeCache struct {
	setHasDeadline    bool
	getHasDeadline    bool
	deleteHasDeadline bool
	setDeadlineDelta  time.Duration
	getDeadlineDelta  time.Duration
	delDeadlineDelta  time.Duration
}

func (c *openAIWSStateStoreTimeoutProbeCache) GetSessionAccountID(ctx context.Context, _ int64, _ string) (int64, error) {
	if deadline, ok := ctx.Deadline(); ok {
		c.getHasDeadline = true
		c.getDeadlineDelta = time.Until(deadline)
	}
	return 123, nil
}

func (c *openAIWSStateStoreTimeoutProbeCache) SetSessionAccountID(ctx context.Context, _ int64, _ string, _ int64, _ time.Duration) error {
	if deadline, ok := ctx.Deadline(); ok {
		c.setHasDeadline = true
		c.setDeadlineDelta = time.Until(deadline)
	}
	return errors.New("set failed")
}

func (c *openAIWSStateStoreTimeoutProbeCache) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}

func (c *openAIWSStateStoreTimeoutProbeCache) DeleteSessionAccountID(ctx context.Context, _ int64, _ string) error {
	if deadline, ok := ctx.Deadline(); ok {
		c.deleteHasDeadline = true
		c.delDeadlineDelta = time.Until(deadline)
	}
	return nil
}

func TestOpenAIWSStateStore_RedisOpsUseShortTimeout(t *testing.T) {
	probe := &openAIWSStateStoreTimeoutProbeCache{}
	store := NewOpenAIWSStateStore(probe)
	ctx := context.Background()
	groupID := int64(5)

	err := store.BindResponseAccount(ctx, groupID, "resp_timeout_probe", 11, time.Minute)
	require.Error(t, err)

	accountID, getErr := store.GetResponseAccount(ctx, groupID, "resp_timeout_probe")
	require.NoError(t, getErr)
	require.Equal(t, int64(11), accountID, "本地缓存命中应优先返回已绑定账号")

	require.NoError(t, store.DeleteResponseAccount(ctx, groupID, "resp_timeout_probe"))

	require.True(t, probe.setHasDeadline, "SetSessionAccountID 应携带独立超时上下文")
	require.True(t, probe.deleteHasDeadline, "DeleteSessionAccountID 应携带独立超时上下文")
	require.False(t, probe.getHasDeadline, "GetSessionAccountID 本用例应由本地缓存命中，不触发 Redis 读取")
	require.Greater(t, probe.setDeadlineDelta, 2*time.Second)
	require.LessOrEqual(t, probe.setDeadlineDelta, 3*time.Second)
	require.Greater(t, probe.delDeadlineDelta, 2*time.Second)
	require.LessOrEqual(t, probe.delDeadlineDelta, 3*time.Second)

	probe2 := &openAIWSStateStoreTimeoutProbeCache{}
	store2 := NewOpenAIWSStateStore(probe2)
	accountID2, err2 := store2.GetResponseAccount(ctx, groupID, "resp_cache_only")
	require.NoError(t, err2)
	require.Equal(t, int64(123), accountID2)
	require.True(t, probe2.getHasDeadline, "GetSessionAccountID 在缓存未命中时应携带独立超时上下文")
	require.Greater(t, probe2.getDeadlineDelta, 2*time.Second)
	require.LessOrEqual(t, probe2.getDeadlineDelta, 3*time.Second)
}

func TestWithOpenAIWSStateStoreRedisTimeout_WithParentContext(t *testing.T) {
	ctx, cancel := withOpenAIWSStateStoreRedisTimeout(context.Background())
	defer cancel()
	require.NotNil(t, ctx)
	_, ok := ctx.Deadline()
	require.True(t, ok, "应附加短超时")
}

func TestOpenAIWSStateStore_ResponseAccountGroupNamespaceIsolation(t *testing.T) {
	store := NewOpenAIWSStateStore(nil)
	ctx := context.Background()

	require.NoError(t, store.BindResponseAccount(ctx, 10, "resp_shared", 1001, time.Minute))
	require.NoError(t, store.BindResponseAccount(ctx, 20, "resp_shared", 2002, time.Minute))

	got10, err := store.GetResponseAccount(ctx, 10, "resp_shared")
	require.NoError(t, err)
	require.Equal(t, int64(1001), got10)

	got20, err := store.GetResponseAccount(ctx, 20, "resp_shared")
	require.NoError(t, err)
	require.Equal(t, int64(2002), got20)

	got30, err := store.GetResponseAccount(ctx, 30, "resp_shared")
	require.NoError(t, err)
	require.Zero(t, got30, "未绑定该 response_id 的分组不得跨组命中本地热缓存")

	require.NoError(t, store.DeleteResponseAccount(ctx, 10, "resp_shared"))
	got10AfterDelete, err := store.GetResponseAccount(ctx, 10, "resp_shared")
	require.NoError(t, err)
	require.Zero(t, got10AfterDelete)

	got20AfterDelete, err := store.GetResponseAccount(ctx, 20, "resp_shared")
	require.NoError(t, err)
	require.Equal(t, int64(2002), got20AfterDelete, "删除其他分组的绑定不得影响当前分组")
}

type openAIWSStateStoreCancelProbeCache struct {
	stubGatewayCache
	setCtxErr    error
	setDeadline  time.Time
	setCallCount int
}

func (c *openAIWSStateStoreCancelProbeCache) SetSessionAccountID(ctx context.Context, _ int64, _ string, _ int64, _ time.Duration) error {
	c.setCallCount++
	c.setCtxErr = ctx.Err()
	if dl, ok := ctx.Deadline(); ok {
		c.setDeadline = dl
	}
	return ctx.Err()
}

func TestOpenAIWSStateStore_BindSurvivesCanceledContext(t *testing.T) {
	probe := &openAIWSStateStoreCancelProbeCache{}
	store := NewOpenAIWSStateStore(probe)
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	startedAt := time.Now()
	require.NoError(t, store.BindResponseAccount(canceledCtx, 7, "resp_canceled_ws", 901, time.Minute))
	require.Equal(t, 1, probe.setCallCount)
	require.NoError(t, probe.setCtxErr)
	require.True(t, probe.setDeadline.After(startedAt))
	require.LessOrEqual(t, probe.setDeadline.Sub(startedAt), openAIWSStateStoreRedisTimeout+100*time.Millisecond)
}

func TestOpenAIWSStateStore_DetachedRedisTimeoutDoesNotRestartExpiredDeadline(t *testing.T) {
	expiredAt := time.Now().Add(-50 * time.Millisecond)
	expiredCtx, cancelExpired := context.WithDeadline(context.Background(), expiredAt)
	defer cancelExpired()

	detachedExpired, cancel1 := withOpenAIWSStateStoreDetachedRedisTimeout(expiredCtx)
	defer cancel1()
	require.ErrorIs(t, detachedExpired.Err(), context.DeadlineExceeded, "expired caller deadline must not be restarted")
	dl1, ok := detachedExpired.Deadline()
	require.True(t, ok)
	require.False(t, dl1.After(expiredAt.Add(time.Millisecond)))

	// Calling detached helper again after an internal budget expires must not renew it.
	shortCtx, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	budgetCtx, cancel2 := withOpenAIWSStateStoreDetachedRedisTimeout(shortCtx)
	defer cancel2()
	time.Sleep(35 * time.Millisecond)
	require.ErrorIs(t, budgetCtx.Err(), context.DeadlineExceeded)

	reusedCtx, cancel3 := withOpenAIWSStateStoreDetachedRedisTimeout(budgetCtx)
	defer cancel3()
	require.ErrorIs(t, reusedCtx.Err(), context.DeadlineExceeded, "exhausted internal budget must not be renewed")
}

func TestRemovePreviousResponseIDFromBody_EdgeCases(t *testing.T) {
	require.Equal(t, []byte{}, RemovePreviousResponseIDFromBody([]byte{}))
	require.Nil(t, RemovePreviousResponseIDFromBody(nil))

	noPrev := []byte(`{"model":"gpt-5","input":"hi"}`)
	require.Equal(t, noPrev, RemovePreviousResponseIDFromBody(noPrev))

	withPrev := []byte(`{"model":"gpt-5","previous_response_id":"resp_abc","input":"hi"}`)
	stripped := RemovePreviousResponseIDFromBody(withPrev)
	require.NotContains(t, string(stripped), "previous_response_id")
	require.Contains(t, string(stripped), `"model":"gpt-5"`)
	require.Contains(t, string(stripped), `"input":"hi"`)

	emptyPrev := []byte(`{"model":"gpt-5","previous_response_id":""}`)
	strippedEmpty := RemovePreviousResponseIDFromBody(emptyPrev)
	require.NotContains(t, string(strippedEmpty), "previous_response_id")
}
