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

type wsAPIKeySlotCache struct {
	ac96SlotCache
	apiKeyTracked  chan ac96Slot
	apiKeyReleased chan ac96Slot
}

var _ service.APIKeyConcurrencyCache = (*wsAPIKeySlotCache)(nil)

func (c *wsAPIKeySlotCache) TrackAPIKeySlot(_ context.Context, apiKeyID int64, requestID string) error {
	c.apiKeyTracked <- ac96Slot{id: apiKeyID, key: requestID}
	return nil
}

func (c *wsAPIKeySlotCache) ReleaseAPIKeySlot(ctx context.Context, apiKeyID int64, requestID string) error {
	assert.NoError(c.t, ctx.Err())
	c.apiKeyReleased <- ac96Slot{id: apiKeyID, key: requestID}
	return nil
}

func (c *wsAPIKeySlotCache) GetAPIKeyConcurrencyBatch(_ context.Context, apiKeyIDs []int64) (map[int64]int, error) {
	out := make(map[int64]int, len(apiKeyIDs))
	for _, id := range apiKeyIDs {
		out[id] = 0
	}
	return out, nil
}

func TestOpenAIResponsesWebSocket_APIKeyConcurrencyTrackedAcrossTurnsAndReleased(t *testing.T) {
	userAcquired, accountAcquired := make(chan ac96Slot, 4), make(chan ac96Slot, 4)
	cache := &wsAPIKeySlotCache{
		ac96SlotCache: ac96SlotCache{
			t:               t,
			userReleased:    make(chan ac96Slot, 4),
			accountReleased: make(chan ac96Slot, 4),
		},
		apiKeyTracked:  make(chan ac96Slot, 4),
		apiKeyReleased: make(chan ac96Slot, 4),
	}
	cache.acquireUserSlotFn = func(_ context.Context, id int64, limit int, key string) (bool, error) {
		userAcquired <- ac96Slot{id, key}
		return true, nil
	}
	cache.acquireAccountSlotFn = func(_ context.Context, id int64, limit int, key string) (bool, error) {
		accountAcquired <- ac96Slot{id, key}
		return true, nil
	}

	account := newOpenAIWSSilentRetryAccount(96021, "ws-apikey-slot", wsRetryFirstUpstreamURL, 0)
	turn2Started := make(chan struct{})
	upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if !assert.NoError(t, err) {
			return
		}
		defer conn.CloseNow()
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		// Turn 1: read request and respond with completed event.
		_, _, err = conn.Read(ctx)
		if !assert.NoError(t, err) {
			return
		}
		err = conn.Write(ctx, coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_turn1","model":"gpt-5.4","usage":{"input_tokens":5,"output_tokens":3}}}`))
		if !assert.NoError(t, err) {
			return
		}

		// Turn 2: read request and keep turn open until client disconnects.
		_, _, err = conn.Read(ctx)
		if !assert.NoError(t, err) {
			return
		}
		close(turn2Started)
		_, _, _ = conn.Read(ctx)
	}))

	upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, upstream, upstream)
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	router := newOpenAIWSSilentRetryRouterWithConcurrency(t, []service.Account{account}, usage, false, upstreamClient, cache)
	handlerDone := make(chan struct{})
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		router.ServeHTTP(w, r)
	}))

	conn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer conn.CloseNow()

	// Turn 1: initial acquire + normal completion release via AfterTurn -> releaseTurnSlots.
	writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"gpt-5.4","input":"turn 1","stream":true}`)
	turn1User := ac96Await(t, userAcquired, "turn 1 user slot")
	turn1Key := ac96Await(t, cache.apiKeyTracked, "turn 1 api key slot")
	turn1Account := ac96Await(t, accountAcquired, "turn 1 account slot")
	require.Equal(t, int64(1901), turn1Key.id)
	require.NotEmpty(t, turn1Key.key)

	readCtx, readCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer readCancel()
	_, msg, err := conn.Read(readCtx)
	require.NoError(t, err)
	require.Contains(t, string(msg), "response.completed")

	require.Equal(t, turn1User, ac96Await(t, cache.userReleased, "turn 1 user release"))
	require.Equal(t, turn1Key, ac96Await(t, cache.apiKeyReleased, "turn 1 api key release"))
	require.Equal(t, turn1Account, ac96Await(t, cache.accountReleased, "turn 1 account release"))

	// Turn 2: BeforeTurn re-acquire + client disconnect release.
	writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"gpt-5.4","input":"turn 2","stream":true}`)
	ac96Await(t, turn2Started, "turn 2 in-flight")
	turn2User := ac96Await(t, userAcquired, "turn 2 user slot")
	turn2Key := ac96Await(t, cache.apiKeyTracked, "turn 2 api key slot")
	turn2Account := ac96Await(t, accountAcquired, "turn 2 account slot")
	require.Equal(t, int64(1901), turn2Key.id)
	require.NotEqual(t, turn1Key.key, turn2Key.key)

	require.NoError(t, conn.CloseNow())
	require.Equal(t, turn2User, ac96Await(t, cache.userReleased, "turn 2 user release"))
	require.Equal(t, turn2Key, ac96Await(t, cache.apiKeyReleased, "turn 2 api key release"))
	require.Equal(t, turn2Account, ac96Await(t, cache.accountReleased, "turn 2 account release"))
	ac96Await(t, handlerDone, "handler completion")
}
