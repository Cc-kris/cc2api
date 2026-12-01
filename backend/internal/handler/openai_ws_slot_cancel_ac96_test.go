package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type ac96Slot struct {
	id  int64
	key string
}

type ac96SlotCache struct {
	concurrencyCacheMock
	userReleased, accountReleased chan ac96Slot
	t                             *testing.T
}

func (c *ac96SlotCache) ReleaseUserSlot(ctx context.Context, id int64, key string) error {
	assert.NoError(c.t, ctx.Err())
	c.userReleased <- ac96Slot{id, key}
	return c.concurrencyCacheMock.ReleaseUserSlot(ctx, id, key)
}

func (c *ac96SlotCache) ReleaseAccountSlot(ctx context.Context, id int64, key string) error {
	assert.NoError(c.t, ctx.Err())
	c.accountReleased <- ac96Slot{id, key}
	return c.concurrencyCacheMock.ReleaseAccountSlot(ctx, id, key)
}

func ac96Await[T any](t *testing.T, ch <-chan T, phase string) T {
	t.Helper()
	select {
	case result := <-ch:
		return result
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", phase)
		var zero T
		return zero
	}
}

func TestOpenAIResponsesWebSocket_AC96ClientDisconnectReleasesTurnSlots(t *testing.T) {
	userAcquired, accountAcquired := make(chan ac96Slot, 4), make(chan ac96Slot, 4)
	cache := &ac96SlotCache{
		t: t, userReleased: make(chan ac96Slot, 4), accountReleased: make(chan ac96Slot, 4),
	}
	cache.acquireUserSlotFn = func(_ context.Context, id int64, limit int, key string) (bool, error) {
		assert.Equal(t, 1, limit)
		userAcquired <- ac96Slot{id, key}
		return true, nil
	}
	cache.acquireAccountSlotFn = func(_ context.Context, id int64, limit int, key string) (bool, error) {
		assert.Equal(t, 1, limit)
		accountAcquired <- ac96Slot{id, key}
		return true, nil
	}
	account := newOpenAIWSSilentRetryAccount(96011, "ac96-cancel", wsRetryFirstUpstreamURL, 0)
	upstreamStarted := make(chan struct{})
	upstreamEnded := make(chan error, 1)
	upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		_, _, err = conn.Read(ctx)
		if !assert.NoError(t, err) {
			return
		}
		close(upstreamStarted)
		_, _, err = conn.Read(ctx)
		upstreamEnded <- err
	}))
	upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	router := newOpenAIWSSilentRetryRouterWithConcurrency(t, []service.Account{account}, usage, true, upstreamClient, cache)
	handlerDone := make(chan struct{})
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		router.ServeHTTP(w, r)
	}))
	conn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer conn.CloseNow()
	writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"gpt-5.4","input":"cancel this turn","stream":true}`)
	ac96Await(t, upstreamStarted, "the in-flight upstream turn")
	user := ac96Await(t, userAcquired, "user slot acquisition")
	selected := ac96Await(t, accountAcquired, "account slot acquisition")
	require.Equal(t, int64(1902), user.id)
	require.Equal(t, account.ID, selected.id)
	require.NotEmpty(t, user.key)
	require.NotEmpty(t, selected.key)
	require.Empty(t, cache.userReleased)
	require.Empty(t, cache.accountReleased)

	require.NoError(t, conn.CloseNow())
	require.Equal(t, user, ac96Await(t, cache.userReleased, "user slot release"))
	require.Equal(t, selected, ac96Await(t, cache.accountReleased, "account slot release"))
	ac96Await(t, handlerDone, "handler completion")
	err := ac96Await(t, upstreamEnded, "upstream connection close")
	require.Error(t, err)
	require.NotErrorIs(t, err, context.DeadlineExceeded)
	require.Empty(t, cache.userReleased)
	require.Empty(t, cache.accountReleased)
	require.Empty(t, userAcquired)
	require.Empty(t, accountAcquired)
	require.Empty(t, usage.created)
}
