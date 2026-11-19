package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestV06AC127ExactUnavailableResponseReplay(t *testing.T) {
	const unavailable = "previous_response_id is not available for this user"
	const complete = `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":"first"},{"role":"assistant","content":[{"type":"tool_use","id":"call_fixture","name":"lookup","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_fixture","content":"found"},{"type":"text","text":"continue"}]}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`
	const unpaired = `{"model":"claude-sonnet-4-5","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_fixture","content":"result from prior response"},{"type":"text","text":"continue"}]}]}`
	for _, tc := range []struct {
		name, message, body string
		wantAttempts        int
		pair, retryFails    bool
	}{
		{"exact error replays one complete pair", unavailable, complete, 2, true, false},
		{"failed replay does not loop", unavailable, complete, 2, true, true},
		{"different message is not retried", "previous_response_id is not available for this project", complete, 1, false, true},
		{"unpaired result is not sent on full replay", unavailable, unpaired, 2, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			makeError := func(message string) *http.Response {
				return &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"error":{"message":"` + message + `","type":"invalid_request_error"}}`))}
			}
			upstream := &httpUpstreamRecorder{responses: []*http.Response{makeError(tc.message)}}
			if tc.wantAttempts == 2 {
				if tc.retryFails {
					upstream.responses = append(upstream.responses, makeError(unavailable))
				} else {
					upstream.responses = append(upstream.responses, openAICompatSSECompletedResponse("resp_fixture", "gpt-5.3-codex"))
				}
			}
			svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://api.openai.com/v1"}}
			ctx := context.Background()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			body := []byte(tc.body)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
			svc.bindOpenAICompatSessionResponseID(ctx, c, account, "fixture-cache-key", "resp_missing")

			result, err := svc.ForwardAsAnthropic(ctx, c, account, body, "fixture-cache-key", "gpt-5.3-codex")
			if tc.retryFails {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, "resp_fixture", result.ResponseID)
			}
			require.Len(t, upstream.bodies, tc.wantAttempts)
			require.Equal(t, "resp_missing", gjson.GetBytes(upstream.bodies[0], "previous_response_id").String())
			if tc.wantAttempts == 1 {
				return
			}
			replay := upstream.bodies[1]
			require.False(t, gjson.GetBytes(replay, "previous_response_id").Exists())
			var calls, outputs []string
			for _, item := range gjson.GetBytes(replay, "input").Array() {
				switch item.Get("type").String() {
				case "function_call":
					calls = append(calls, item.Get("call_id").String())
				case "function_call_output":
					outputs = append(outputs, item.Get("call_id").String())
				}
			}
			if tc.pair {
				require.Equal(t, []string{"call_fixture"}, calls)
				require.Equal(t, calls, outputs)
			} else {
				require.Empty(t, calls)
				require.Empty(t, outputs)
			}
			require.Contains(t, string(replay), `"text":"continue"`)
		})
	}
}

func TestV06AC128ReplayResentHistoryWithoutDuplicatingPairs(t *testing.T) {
	previous := []json.RawMessage{
		json.RawMessage(`{"role":"user","content":"original"}`),
		json.RawMessage(`{"type":"function_call","call_id":"historical-orphan","name":"lookup","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call","call_id":"paired","name":"lookup","arguments":"{}"}`),
		json.RawMessage(`{"type":"function_call_output","call_id":"paired","output":"found"}`),
		json.RawMessage(`{"type":"function_call","call_id":"cross-turn","name":"lookup","arguments":"{}"}`),
	}
	current := []json.RawMessage{
		json.RawMessage(`{"type":"item_reference","id":"historical-orphan"}`),
		json.RawMessage(`{"type":"function_call_output","call_id":"cross-turn","output":"done"}`),
		json.RawMessage(`{"type":"function_call","call_id":"current-orphan","name":"lookup","arguments":"{}"}`),
	}
	for _, mode := range []string{"delta", "full history", "cleaned history"} {
		t.Run(mode, func(t *testing.T) {
			want := append([]json.RawMessage{previous[0], previous[2], previous[3], previous[4]}, current...)
			input := current
			switch mode {
			case "full history":
				input = append(append([]json.RawMessage(nil), previous...), current...)
			case "cleaned history":
				input = want
			}
			payload, err := json.Marshal(map[string]any{"input": input, "previous_response_id": "resp_history"})
			require.NoError(t, err)
			got, exists, err := buildOpenAIWSReplayInputSequence(previous, true, payload, true)
			require.NoError(t, err)
			require.True(t, exists)
			require.Len(t, got, len(want))
			for i, item := range want {
				require.JSONEq(t, string(item), string(got[i]))
			}
		})
	}
}

func TestV06AC128HTTPBridgeExplicitToolsReplaceInherited(t *testing.T) {
	const turns = 5
	upstream := &httpUpstreamRecorder{}
	for i := 0; i < turns; i++ {
		upstream.responses = append(upstream.responses, openAICompatSSECompletedResponse("resp_fixture", "gpt-5"))
	}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := &Account{ID: 113, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "fixture-key", "base_url": "https://api.openai.com/v1"}}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
	for i, body := range []string{
		`{"type":"response.create","model":"gpt-5","tools":[{"type":"custom","name":"old_tool"}],"input":"first"}`,
		`{"type":"response.create","model":"gpt-5","tools":[{"type":"custom","name":"new_tool"}],"input":"replace"}`,
		`{"type":"response.create","model":"gpt-5","input":[{"type":"custom_tool_call","call_id":"call_keep","name":"new_tool","input":"test"}]}`,
		`{"type":"response.create","model":"gpt-5","tools":[],"input":"clear"}`,
		`{"type":"response.create","model":"gpt-5","input":"after clear"}`,
	} {
		_, err := svc.proxyOpenAIWSHTTPBridgeTurn(context.Background(), c, account, "fixture-key", []byte(body), len(body), "gpt-5", "", "", "", "", i+1, func([]byte) error { return nil })
		require.NoError(t, err)
	}
	require.Len(t, upstream.bodies, turns)
	for i, want := range []string{"old_tool", "new_tool", "new_tool"} {
		tools := gjson.GetBytes(upstream.bodies[i], "tools").Array()
		require.Len(t, tools, 1)
		require.Equal(t, want, tools[0].Get("name").String())
		require.Equal(t, "function", tools[0].Get("type").String())
	}
	require.Equal(t, "function_call", gjson.GetBytes(upstream.bodies[2], "input.0.type").String())
	require.Equal(t, "call_keep", gjson.GetBytes(upstream.bodies[2], "input.0.call_id").String())
	for _, body := range upstream.bodies[3:] {
		require.Empty(t, gjson.GetBytes(body, "tools").Array())
	}
}
