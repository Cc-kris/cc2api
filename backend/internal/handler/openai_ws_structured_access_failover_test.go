package handler

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIResponsesWebSocket_StructuredAccessFailureSwitchesBeforeOutput(t *testing.T) {
	const privateMarker = "fixture internal account detail"
	const failure = `{"type":"response.failed","response":{"id":"resp_rejected","status":"failed","error":{"code":"workspace_suspended","message":"` + privateMarker + `"}}}`
	const success = `{"type":"response.completed","response":{"id":"resp_recovered","model":"gpt-5.4","usage":{"input_tokens":2,"output_tokens":1}}}`
	first := newOpenAIWSSilentRetryAccount(9511, "ws-first-account-access", wsRetryFirstUpstreamURL, 0)
	second := newOpenAIWSSilentRetryAccount(9512, "ws-second-account-access", wsRetrySecondUpstreamURL, 1)
	first.Credentials["api_key"] = "fixture-first-access"
	second.Credentials["api_key"] = "fixture-second-access"

	var firstHits, secondHits atomic.Int32
	upstream := func(hits *atomic.Int32, bearer, event string) *inMemoryHTTPServer {
		return newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if !assert.Equal(t, http.MethodGet, r.Method) || !assert.Equal(t, "/v1/responses", r.URL.RequestURI()) ||
				!assert.Equal(t, "Bearer "+bearer, r.Header.Get("Authorization")) {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			conn, err := coderws.Accept(w, r, nil)
			if !assert.NoError(t, err) {
				return
			}
			defer conn.CloseNow()
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			kind, payload, err := conn.Read(ctx)
			if !assert.NoError(t, err) {
				return
			}
			assert.Equal(t, coderws.MessageText, kind)
			assert.Equal(t, "response.create", gjson.GetBytes(payload, "type").String())
			assert.Equal(t, "fixture hello", gjson.GetBytes(payload, "input").String())
			assert.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(event)))
		}))
	}
	firstServer := upstream(&firstHits, first.GetOpenAIApiKey(), failure)
	secondServer := upstream(&secondHits, second.GetOpenAIApiKey(), success)
	upstreamClient := newOpenAITwoOriginFixtureClient(t, wsRetryFirstHost, wsRetrySecondHost, firstServer, secondServer)
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	// The legacy ingress mode selects the native context pool for these accounts.
	router := newOpenAIWSSilentRetryHandlerTestRouter(t, []service.Account{first, second}, usage, false, upstreamClient)
	server := newInMemoryHTTPServerHandle(t, router)
	conn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer conn.CloseNow()
	writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"gpt-5.4","input":"fixture hello","stream":true}`)

	kind, event, err := readOpenAIWSTestMessage(t, conn)
	require.NoError(t, err)
	require.Equal(t, coderws.MessageText, kind)
	require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String(), "no failure frame from the rejected account may precede success")
	require.Equal(t, "resp_recovered", gjson.GetBytes(event, "response.id").String())
	require.NotContains(t, string(event), privateMarker)
	require.NoError(t, conn.Close(coderws.StatusNormalClosure, "done"))
	require.EqualValues(t, 1, firstHits.Load(), "a structured account failure must not retry the same account")
	require.EqualValues(t, 1, secondHits.Load())
	select {
	case entry := <-usage.created:
		require.Equal(t, second.ID, entry.AccountID)
		require.Equal(t, 2, entry.InputTokens)
		require.Equal(t, 1, entry.OutputTokens)
	case <-time.After(3 * time.Second):
		t.Fatal("missing recovered WebSocket usage")
	}
	require.Empty(t, usage.created, "rejected attempts must not record usage")
}
