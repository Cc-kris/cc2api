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

func TestV06AC128LoopbackHistoryAndToolsStayOnTheirSocket(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.Enabled = true
	cfg.Gateway.OpenAIWS.APIKeyEnabled = true
	cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
	cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
	const priorCalls = `[{"type":"function_call","id":"fc_paired","call_id":"call_paired","name":"lookup","arguments":"{}"},{"type":"function_call","id":"fc_orphan","call_id":"call_orphan","name":"lookup","arguments":"{}"}]`
	terminal := func(id, output string) *http.Response {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":` + output + `}}` + "\n\n")),
		}
	}
	upstream := &httpUpstreamRecorder{responses: []*http.Response{
		terminal("resp_first", priorCalls), terminal("resp_second", `[]`), terminal("resp_third", `[]`), terminal("resp_separate", `[]`),
	}}
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector()}
	account := &Account{ID: 128, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Extra: map[string]any{"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModeHTTPBridge}}
	done := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := coderws.Accept(w, r, nil)
		if err != nil {
			done <- err
			return
		}
		defer conn.CloseNow()
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = r
		_, first, err := conn.Read(r.Context())
		if err != nil {
			done <- err
			return
		}
		done <- svc.ProxyResponsesWebSocketFromClient(r.Context(), c, conn, account, "fixture-token", first, nil)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	exchange := func(frames ...string) {
		t.Helper()
		conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
		require.NoError(t, err)
		defer conn.CloseNow()
		for _, frame := range frames {
			require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(frame)))
			_, event, err := conn.Read(ctx)
			require.NoError(t, err)
			require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
		}
		require.NoError(t, conn.Close(coderws.StatusNormalClosure, "fixture complete"))
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-ctx.Done():
			t.Fatal("WS bridge did not exit")
		}
	}
	const prefix = `{"type":"response.create","model":"gpt-5.4"`
	exchange(
		prefix+`,"input":"initial task","tools":[{"type":"custom","name":"draft"}]}`,
		prefix+`,"previous_response_id":"resp_first","input":[{"type":"item_reference","id":"call_orphan"},{"type":"function_call_output","call_id":"call_paired","output":"sample result"},{"type":"custom_tool_call","id":"ctc_fixture","call_id":"call_current","name":"draft","input":"short draft"}]}`,
		prefix+`,"input":"replace tools","tools":[{"type":"custom","name":"review"}]}`,
	)
	exchange(prefix + `,"input":"new socket"}`)
	require.Len(t, upstream.bodies, 4)
	followup := gjson.ParseBytes(upstream.bodies[1])
	require.False(t, followup.Get("previous_response_id").Exists())
	require.Equal(t, "draft", followup.Get("tools.0.name").String())
	require.Equal(t, int64(1), followup.Get("tools.#").Int())
	items := followup.Get("input").Array()
	require.Len(t, items, 5)
	require.Equal(t, "call_paired", items[1].Get("call_id").String())
	require.JSONEq(t, `{"type":"item_reference","id":"call_orphan"}`, items[2].Raw)
	require.Equal(t, "call_paired", items[3].Get("call_id").String())
	require.Equal(t, "function_call", items[4].Get("type").String())
	require.Equal(t, "call_current", items[4].Get("call_id").String())
	require.False(t, strings.HasPrefix(items[4].Get("id").String(), "ctc_"))
	replacement := gjson.ParseBytes(upstream.bodies[2])
	require.Equal(t, int64(1), replacement.Get("tools.#").Int())
	require.Equal(t, "review", replacement.Get("tools.0.name").String())
	separate := gjson.ParseBytes(upstream.bodies[3])
	require.False(t, separate.Get("tools").Exists())
	require.Equal(t, "new socket", separate.Get("input").String())
}
