//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func buildV13R26CustomToolLifecycleSSE(responseID, itemID, callID, argDelta1, argDelta2, fullArgs string) string {
	lines := []string{
		`data: {"type":"response.created","sequence_number":0,"response":{"id":"` + responseID + `","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"` + itemID + `","call_id":"` + callID + `","name":"exec","arguments":"","status":"in_progress"}}`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":2,"output_index":0,"item_id":"` + itemID + `","delta":"` + argDelta1 + `"}`,
		`data: {"type":"response.function_call_arguments.delta","sequence_number":3,"output_index":0,"item_id":"` + itemID + `","delta":"` + argDelta2 + `"}`,
		`data: {"type":"response.function_call_arguments.done","sequence_number":4,"output_index":0,"item_id":"` + itemID + `","call_id":"` + callID + `","name":"exec","arguments":"` + fullArgs + `"}`,
		`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"type":"function_call","id":"` + itemID + `","call_id":"` + callID + `","name":"exec","arguments":"` + fullArgs + `","status":"completed"}}`,
		`data: {"type":"response.completed","sequence_number":6,"response":{"id":"` + responseID + `","model":"gpt-5.6-sol","status":"completed","output":[{"type":"function_call","id":"` + itemID + `","call_id":"` + callID + `","name":"exec","arguments":"` + fullArgs + `","status":"completed"}],"usage":{"input_tokens":11,"output_tokens":4}}}`,
	}
	return strings.Join(lines, "\n\n") + "\n\n"
}

func newV13R26APIKeyWSBridgeHarness(
	t *testing.T,
	responses []*http.Response,
) (*httpUpstreamRecorder, *coderws.Conn, <-chan error, func()) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	upstream := &httpUpstreamRecorder{responses: responses}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.HTTPBridgeEnabled = true
	cfg.Gateway.OpenAIWS.HTTPBridgeThresholdBytes = 1
	cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
	cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

	svc := &OpenAIGatewayService{
		cfg:              cfg,
		httpUpstream:     upstream,
		cache:            &stubGatewayCache{},
		openaiWSResolver: NewOpenAIWSProtocolResolver(cfg),
		toolCorrector:    NewCodexToolCorrector(),
	}
	account := &Account{
		ID:          9261,
		Name:        "v13-r26-api-key-ws-bridge-restore",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"api_key": "sk-upstream"},
		Extra:       map[string]any{"responses_websockets_v2_enabled": true},
		Concurrency: 1,
		Status:      StatusActive,
		Schedulable: true,
	}

	errCh := make(chan error, 1)
	wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			errCh <- err
			return
		}
		defer func() { _ = conn.CloseNow() }()
		readCtx, cancelRead := context.WithTimeout(r.Context(), 3*time.Second)
		_, firstMessage, err := conn.Read(readCtx)
		cancelRead()
		if err != nil {
			errCh <- err
			return
		}
		rec := httptest.NewRecorder()
		ginCtx, _ := gin.CreateTestContext(rec)
		ginCtx.Request = r.Clone(r.Context())
		errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, account, "sk-test", firstMessage, nil)
	}))

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
	cancelDial()
	require.NoError(t, err)

	cleanup := func() {
		_ = clientConn.CloseNow()
		wsServer.Close()
	}
	return upstream, clientConn, errCh, cleanup
}

func sendAndCollectTurnEvents(t *testing.T, clientConn *coderws.Conn, payload string) [][]byte {
	t.Helper()
	wctx, wcancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer wcancel()
	require.NoError(t, clientConn.Write(wctx, coderws.MessageText, []byte(payload)))

	var events [][]byte
	for {
		rctx, rcancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, event, err := clientConn.Read(rctx)
		rcancel()
		require.NoError(t, err)
		events = append(events, event)
		if isOpenAIWSTerminalEvent(gjson.GetBytes(event, "type").String()) {
			return events
		}
	}
}

func assertRestoredCustomToolTurnEvents(t *testing.T, events [][]byte, wantItemID, wantCallID, wantName, wantInput string) {
	t.Helper()
	require.Len(t, events, 6, "function_call_arguments.delta frames must be suppressed while done expands to delta+done")

	eventTypes := make([]string, 0, len(events))
	for i, ev := range events {
		eventTypes = append(eventTypes, gjson.GetBytes(ev, "type").String())
		require.Equal(t, int64(i), gjson.GetBytes(ev, "sequence_number").Int(), "event %d sequence_number must stay continuous", i)
	}
	require.Equal(t, []string{
		"response.created",
		"response.output_item.added",
		"response.custom_tool_call_input.delta",
		"response.custom_tool_call_input.done",
		"response.output_item.done",
		"response.completed",
	}, eventTypes)

	addedItem := gjson.GetBytes(events[1], "item")
	require.Equal(t, "custom_tool_call", addedItem.Get("type").String())
	require.Equal(t, wantItemID, addedItem.Get("id").String())
	require.Equal(t, wantCallID, addedItem.Get("call_id").String())
	require.Equal(t, wantName, addedItem.Get("name").String())
	require.False(t, addedItem.Get("arguments").Exists())

	inputDelta := gjson.ParseBytes(events[2])
	require.Equal(t, int64(0), inputDelta.Get("output_index").Int())
	require.Equal(t, wantItemID, inputDelta.Get("item_id").String())
	require.Equal(t, wantInput, inputDelta.Get("delta").String())

	inputDone := gjson.ParseBytes(events[3])
	require.Equal(t, int64(0), inputDone.Get("output_index").Int())
	require.Equal(t, wantItemID, inputDone.Get("item_id").String())
	require.Equal(t, wantCallID, inputDone.Get("call_id").String())
	require.Equal(t, wantName, inputDone.Get("name").String())
	require.Equal(t, wantInput, inputDone.Get("input").String())

	doneItem := gjson.GetBytes(events[4], "item")
	require.Equal(t, "custom_tool_call", doneItem.Get("type").String())
	require.Equal(t, wantItemID, doneItem.Get("id").String())
	require.Equal(t, wantCallID, doneItem.Get("call_id").String())
	require.Equal(t, wantName, doneItem.Get("name").String())
	require.Equal(t, wantInput, doneItem.Get("input").String())
	require.False(t, doneItem.Get("arguments").Exists())

	completedOut := gjson.GetBytes(events[5], "response.output.0")
	require.Equal(t, "custom_tool_call", completedOut.Get("type").String())
	require.Equal(t, wantItemID, completedOut.Get("id").String())
	require.Equal(t, wantCallID, completedOut.Get("call_id").String())
	require.Equal(t, wantName, completedOut.Get("name").String())
	require.Equal(t, wantInput, completedOut.Get("input").String())
	require.False(t, completedOut.Get("arguments").Exists())
}

// V13-R26: OpenAI API Key WS HTTP bridge lowers custom/tool_search/namespace tools
// to function tools on outbound requests and must restore the full streaming
// lifecycle and terminal response.completed output back to the client protocol
// on both initial turns and follow-up turns that omit tools.
func TestV13R26_OpenAIAPIKeyWSHTTPBridge_RestoresClientToolProtocol(t *testing.T) {
	t.Run("custom tool full lifecycle restored on initial turn and follow-up omitting tools", func(t *testing.T) {
		turn1SSE := buildV13R26CustomToolLifecycleSSE(
			"resp_r26_turn1", "fc_r26_turn1", "call_r26_turn1",
			`{\"input\":`, `\"pwd\"}`, `{\"input\":\"pwd\"}`,
		)
		turn2SSE := buildV13R26CustomToolLifecycleSSE(
			"resp_r26_turn2", "fc_r26_turn2", "call_r26_turn2",
			`{\"input\":\"ls `, `-la\"}`, `{\"input\":\"ls -la\"}`,
		)

		upstream, clientConn, errCh, cleanup := newV13R26APIKeyWSBridgeHarness(t, []*http.Response{
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(turn1SSE)),
			},
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(turn2SSE)),
			},
		})
		defer cleanup()

		turn1Events := sendAndCollectTurnEvents(
			t,
			clientConn,
			`{"type":"response.create","model":"gpt-5.6-sol","stream":true,"tools":[{"type":"custom","name":"exec"}],"input":"run pwd"}`,
		)
		assertRestoredCustomToolTurnEvents(t, turn1Events, "ctc_r26_turn1", "call_r26_turn1", "exec", "pwd")

		turn2Events := sendAndCollectTurnEvents(
			t,
			clientConn,
			`{"type":"response.create","model":"gpt-5.6-sol","stream":true,"previous_response_id":"resp_r26_turn1","input":[{"type":"custom_tool_call_output","id":"ctco_r26_turn1","call_id":"call_r26_turn1","output":"/workspace"}]}`,
		)
		assertRestoredCustomToolTurnEvents(t, turn2Events, "ctc_r26_turn2", "call_r26_turn2", "exec", "ls -la")

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case proxyErr := <-errCh:
			require.NoError(t, proxyErr)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for bridge shutdown")
		}

		require.Len(t, upstream.bodies, 2)

		turn1Upstream := gjson.ParseBytes(upstream.bodies[0])
		require.Equal(t, "function", turn1Upstream.Get("tools.0.type").String())
		require.Equal(t, "exec", turn1Upstream.Get("tools.0.name").String())

		turn2Upstream := gjson.ParseBytes(upstream.bodies[1])
		require.Equal(t, "function", turn2Upstream.Get("tools.0.type").String())
		require.Equal(t, "exec", turn2Upstream.Get("tools.0.name").String())
		turn2Input := turn2Upstream.Get("input").Array()
		require.Len(t, turn2Input, 3)
		require.Equal(t, "function_call", turn2Input[1].Get("type").String())
		require.Equal(t, "fc_r26_turn1", turn2Input[1].Get("id").String())
		require.Equal(t, "call_r26_turn1", turn2Input[1].Get("call_id").String())
		require.Equal(t, "function_call_output", turn2Input[2].Get("type").String())
		require.Equal(t, "call_r26_turn1", turn2Input[2].Get("call_id").String())
		require.False(t, turn2Input[2].Get("id").Exists())
	})

	t.Run("tool_search and namespace tools restored on OpenAI API Key WS HTTP bridge", func(t *testing.T) {
		sse := strings.Join([]string{
			`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_r26_ns","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"fc_search_1","call_id":"call_search_1","name":"tool_search","arguments":"","status":"in_progress"}}`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":2,"output_index":0,"item_id":"fc_search_1","delta":"{\"query\":\"lookup\"}"}`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":3,"output_index":0,"item_id":"fc_search_1","call_id":"call_search_1","name":"tool_search","arguments":"{\"query\":\"lookup\"}"}`,
			`data: {"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"type":"function_call","id":"fc_search_1","call_id":"call_search_1","name":"tool_search","arguments":"{\"query\":\"lookup\"}","status":"completed"}}`,
			`data: {"type":"response.output_item.added","sequence_number":5,"output_index":1,"item":{"type":"function_call","id":"fc_ns_1","call_id":"call_ns_1","name":"observation__lookup","arguments":"","status":"in_progress"}}`,
			`data: {"type":"response.output_item.done","sequence_number":6,"output_index":1,"item":{"type":"function_call","id":"fc_ns_1","call_id":"call_ns_1","name":"observation__lookup","arguments":"{\"id\":1}","status":"completed"}}`,
			`data: {"type":"response.completed","sequence_number":7,"response":{"id":"resp_r26_ns","model":"gpt-5.6-sol","status":"completed","output":[{"type":"function_call","id":"fc_search_1","call_id":"call_search_1","name":"tool_search","arguments":"{\"query\":\"lookup\"}","status":"completed"},{"type":"function_call","id":"fc_ns_1","call_id":"call_ns_1","name":"observation__lookup","arguments":"{\"id\":1}","status":"completed"}],"usage":{"input_tokens":7,"output_tokens":3}}}`,
		}, "\n\n") + "\n\n"

		upstream, clientConn, errCh, cleanup := newV13R26APIKeyWSBridgeHarness(t, []*http.Response{
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			},
		})
		defer cleanup()

		events := sendAndCollectTurnEvents(
			t,
			clientConn,
			`{"type":"response.create","model":"gpt-5.6-sol","stream":true,"tools":[{"type":"tool_search"},{"type":"namespace","name":"observation","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}],"input":"find tool"}`,
		)

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case proxyErr := <-errCh:
			require.NoError(t, proxyErr)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for bridge shutdown")
		}

		require.Len(t, upstream.bodies, 1)
		require.Equal(t, "tool_search", gjson.GetBytes(upstream.bodies[0], "tools.0.name").String())
		require.Equal(t, "observation__lookup", gjson.GetBytes(upstream.bodies[0], "tools.1.name").String())

		// tool_search function_call_arguments.{delta,done} are suppressed.
		require.Len(t, events, 6)
		require.Equal(t, "tool_search_call", gjson.GetBytes(events[1], "item.type").String())
		require.Equal(t, "tsc_search_1", gjson.GetBytes(events[1], "item.id").String())
		require.Equal(t, "call_search_1", gjson.GetBytes(events[1], "item.call_id").String())

		require.Equal(t, "tool_search_call", gjson.GetBytes(events[2], "item.type").String())
		require.Equal(t, "tsc_search_1", gjson.GetBytes(events[2], "item.id").String())
		require.Equal(t, "call_search_1", gjson.GetBytes(events[2], "item.call_id").String())

		require.Equal(t, "function_call", gjson.GetBytes(events[3], "item.type").String())
		require.Equal(t, "lookup", gjson.GetBytes(events[3], "item.name").String())
		require.Equal(t, "observation", gjson.GetBytes(events[3], "item.namespace").String())

		require.Equal(t, "function_call", gjson.GetBytes(events[4], "item.type").String())
		require.Equal(t, "lookup", gjson.GetBytes(events[4], "item.name").String())
		require.Equal(t, "observation", gjson.GetBytes(events[4], "item.namespace").String())

		completed := gjson.ParseBytes(events[5])
		require.Equal(t, "response.completed", completed.Get("type").String())
		require.Equal(t, "tool_search_call", completed.Get("response.output.0.type").String())
		require.Equal(t, "tsc_search_1", completed.Get("response.output.0.id").String())
		require.Equal(t, "call_search_1", completed.Get("response.output.0.call_id").String())
		require.Equal(t, "client", completed.Get("response.output.0.execution").String())
		require.Equal(t, "function_call", completed.Get("response.output.1.type").String())
		require.Equal(t, "fc_ns_1", completed.Get("response.output.1.id").String())
		require.Equal(t, "call_ns_1", completed.Get("response.output.1.call_id").String())
		require.Equal(t, "lookup", completed.Get("response.output.1.name").String())
		require.Equal(t, "observation", completed.Get("response.output.1.namespace").String())
	})

	t.Run("response.done terminal event restores custom tool_search and namespace output", func(t *testing.T) {
		turn1SSE := strings.Join([]string{
			`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_r26_done_1","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"function_call","id":"fc_done_custom_1","call_id":"call_done_custom_1","name":"exec","arguments":"","status":"in_progress"}}`,
			`data: {"type":"response.function_call_arguments.delta","sequence_number":2,"output_index":0,"item_id":"fc_done_custom_1","delta":"{\"input\":\"pwd\"}"}`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":3,"output_index":0,"item_id":"fc_done_custom_1","call_id":"call_done_custom_1","name":"exec","arguments":"{\"input\":\"pwd\"}"}`,
			`data: {"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"type":"function_call","id":"fc_done_custom_1","call_id":"call_done_custom_1","name":"exec","arguments":"{\"input\":\"pwd\"}","status":"completed"}}`,
			`data: {"type":"response.output_item.added","sequence_number":5,"output_index":1,"item":{"type":"function_call","id":"fc_done_search_1","call_id":"call_done_search_1","name":"tool_search","arguments":"","status":"in_progress"}}`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":6,"output_index":1,"item_id":"fc_done_search_1","call_id":"call_done_search_1","name":"tool_search","arguments":"{\"query\":\"lookup\"}"}`,
			`data: {"type":"response.output_item.done","sequence_number":7,"output_index":1,"item":{"type":"function_call","id":"fc_done_search_1","call_id":"call_done_search_1","name":"tool_search","arguments":"{\"query\":\"lookup\"}","status":"completed"}}`,
			`data: {"type":"response.done","sequence_number":8,"response":{"id":"resp_r26_done_1","model":"gpt-5.6-sol","status":"completed","output":[{"type":"function_call","id":"fc_done_custom_1","call_id":"call_done_custom_1","name":"exec","arguments":"{\"input\":\"pwd\"}","status":"completed"},{"type":"function_call","id":"fc_done_search_1","call_id":"call_done_search_1","name":"tool_search","arguments":"{\"query\":\"lookup\"}","status":"completed"},{"type":"function_call","id":"fc_done_ns_1","call_id":"call_done_ns_1","name":"observation__lookup","arguments":"{\"id\":7}","status":"completed"}],"usage":{"input_tokens":9,"output_tokens":5}}}`,
		}, "\n\n") + "\n\n"
		// Turn 2 emits response.done directly without prior output_item.* events,
		// ensuring terminal-only response.done payloads also restore client tools.
		turn2SSE := strings.Join([]string{
			`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_r26_done_2","model":"gpt-5.6-sol","status":"in_progress","output":[]}}`,
			`data: {"type":"response.done","sequence_number":1,"response":{"id":"resp_r26_done_2","model":"gpt-5.6-sol","status":"completed","output":[{"type":"function_call","id":"fc_done_custom_2","call_id":"call_done_custom_2","name":"exec","arguments":"{\"input\":\"ls\"}","status":"completed"}],"usage":{"input_tokens":5,"output_tokens":2}}}`,
		}, "\n\n") + "\n\n"

		upstream, clientConn, errCh, cleanup := newV13R26APIKeyWSBridgeHarness(t, []*http.Response{
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(turn1SSE)),
			},
			{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(turn2SSE)),
			},
		})
		defer cleanup()

		turn1Events := sendAndCollectTurnEvents(
			t,
			clientConn,
			`{"type":"response.create","model":"gpt-5.6-sol","stream":true,"tools":[{"type":"custom","name":"exec"},{"type":"tool_search"},{"type":"namespace","name":"observation","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}],"input":"run tools"}`,
		)
		require.Len(t, turn1Events, 8)
		for i, ev := range turn1Events {
			require.Equal(t, int64(i), gjson.GetBytes(ev, "sequence_number").Int(), "turn1 event %d sequence_number must stay continuous", i)
		}

		done1 := gjson.ParseBytes(turn1Events[len(turn1Events)-1])
		require.Equal(t, "response.done", done1.Get("type").String())
		require.Equal(t, "custom_tool_call", done1.Get("response.output.0.type").String())
		require.Equal(t, "ctc_done_custom_1", done1.Get("response.output.0.id").String())
		require.Equal(t, "call_done_custom_1", done1.Get("response.output.0.call_id").String())
		require.Equal(t, "exec", done1.Get("response.output.0.name").String())
		require.Equal(t, "pwd", done1.Get("response.output.0.input").String())
		require.False(t, done1.Get("response.output.0.arguments").Exists())

		require.Equal(t, "tool_search_call", done1.Get("response.output.1.type").String())
		require.Equal(t, "tsc_done_search_1", done1.Get("response.output.1.id").String())
		require.Equal(t, "call_done_search_1", done1.Get("response.output.1.call_id").String())
		require.Equal(t, "client", done1.Get("response.output.1.execution").String())
		require.Equal(t, "lookup", done1.Get("response.output.1.arguments.query").String())
		require.False(t, done1.Get("response.output.1.name").Exists())

		require.Equal(t, "function_call", done1.Get("response.output.2.type").String())
		require.Equal(t, "fc_done_ns_1", done1.Get("response.output.2.id").String())
		require.Equal(t, "call_done_ns_1", done1.Get("response.output.2.call_id").String())
		require.Equal(t, "lookup", done1.Get("response.output.2.name").String())
		require.Equal(t, "observation", done1.Get("response.output.2.namespace").String())

		turn2Events := sendAndCollectTurnEvents(
			t,
			clientConn,
			`{"type":"response.create","model":"gpt-5.6-sol","stream":true,"previous_response_id":"resp_r26_done_1","input":[{"type":"custom_tool_call_output","id":"ctco_done_1","call_id":"call_done_custom_1","output":"/workspace"},{"type":"tool_search_output","id":"tso_done_1","call_id":"call_done_search_1","output":{"tools":["lookup"]}},{"type":"function_call_output","call_id":"call_done_ns_1","output":"{\"ok\":true}"}]}`,
		)
		require.Len(t, turn2Events, 2)
		done2 := gjson.ParseBytes(turn2Events[1])
		require.Equal(t, "response.done", done2.Get("type").String())
		require.Equal(t, int64(1), done2.Get("sequence_number").Int())
		require.Equal(t, "custom_tool_call", done2.Get("response.output.0.type").String())
		require.Equal(t, "ctc_done_custom_2", done2.Get("response.output.0.id").String())
		require.Equal(t, "call_done_custom_2", done2.Get("response.output.0.call_id").String())
		require.Equal(t, "exec", done2.Get("response.output.0.name").String())
		require.Equal(t, "ls", done2.Get("response.output.0.input").String())
		require.False(t, done2.Get("response.output.0.arguments").Exists())

		require.NoError(t, clientConn.Close(coderws.StatusNormalClosure, "done"))
		select {
		case proxyErr := <-errCh:
			require.NoError(t, proxyErr)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for bridge shutdown")
		}

		require.Len(t, upstream.bodies, 2)
		// Verify turn 2 replayed turn 1's response.done items (including namespace
		// call that appeared only in response.done) in lowered function form.
		turn2Input := gjson.GetBytes(upstream.bodies[1], "input").Array()
		require.Len(t, turn2Input, 7)
		require.Equal(t, "function_call", turn2Input[1].Get("type").String())
		require.Equal(t, "fc_done_custom_1", turn2Input[1].Get("id").String())
		require.Equal(t, "function_call", turn2Input[2].Get("type").String())
		require.Equal(t, "fc_done_search_1", turn2Input[2].Get("id").String())
		require.Equal(t, "tool_search", turn2Input[2].Get("name").String())
		require.Equal(t, "function_call", turn2Input[3].Get("type").String())
		require.Equal(t, "fc_done_ns_1", turn2Input[3].Get("id").String())
		require.Equal(t, "observation__lookup", turn2Input[3].Get("name").String())
		require.Equal(t, "function_call_output", turn2Input[4].Get("type").String())
		require.Equal(t, "call_done_custom_1", turn2Input[4].Get("call_id").String())
		require.Equal(t, "function_call_output", turn2Input[5].Get("type").String())
		require.Equal(t, "call_done_search_1", turn2Input[5].Get("call_id").String())
		require.Equal(t, "function_call_output", turn2Input[6].Get("type").String())
		require.Equal(t, "call_done_ns_1", turn2Input[6].Get("call_id").String())
	})
}
