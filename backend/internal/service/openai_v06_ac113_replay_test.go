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

func TestV06AC113HTTPBridgeReplaysOnlyUnanchoredToolOutputs(t *testing.T) {
	const call = `{"type":"function_call","id":"fc_lookup","name":"lookup","call_id":"call_lookup","arguments":"{}"}`
	const output = `{"type":"function_call_output","call_id":"call_lookup","output":"result"}`
	for _, tc := range []struct {
		name, input, continuation string
		wantPreviousUser          bool
		unmatched                 bool
	}{
		{name: "complete pair", input: `[` + call + `,` + output + `]`},
		{name: "array delta", input: `[` + output + `]`, wantPreviousUser: true},
		{name: "unmatched output", input: `[{"type":"function_call_output","call_id":"call_unmatched","output":"result"}]`, wantPreviousUser: true, unmatched: true},
		{name: "object delta", input: output, wantPreviousUser: true},
		{name: "explicit continuation", input: `[` + output + `]`, continuation: `,"previous_response_id":"resp_initial"`, wantPreviousUser: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.OAuthEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.ModeRouterV2Enabled = true
			newResponse := func(id, output string) *http.Response {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(`data: {"type":"response.completed","response":{"id":"` + id + `","status":"completed","output":` + output + `}}` + "\n\n"))}
			}
			upstream := &httpUpstreamRecorder{responses: []*http.Response{newResponse("resp_initial", `[`+call+`]`), newResponse("resp_next", `[]`)}}
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream, openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector()}
			account := &Account{ID: 113, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
				Extra: map[string]any{"openai_oauth_responses_websockets_v2_mode": OpenAIWSIngressModeHTTPBridge, "responses_websockets_v2_enabled": true}}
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
			conn, _, err := coderws.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			require.NoError(t, err)
			defer conn.CloseNow()
			for _, payload := range []string{`{"type":"response.create","model":"gpt-5.4","input":"earlier question"}`, `{"type":"response.create","model":"gpt-5.4","input":` + tc.input + tc.continuation + `}`} {
				require.NoError(t, conn.Write(ctx, coderws.MessageText, []byte(payload)))
				_, event, readErr := conn.Read(ctx)
				require.NoError(t, readErr)
				require.Equal(t, "response.completed", gjson.GetBytes(event, "type").String())
			}
			require.NoError(t, conn.Close(coderws.StatusNormalClosure, "fixture complete"))
			select {
			case err = <-done:
				require.NoError(t, err)
			case <-ctx.Done():
				t.Fatal("WS bridge did not exit")
			}
			require.Len(t, upstream.bodies, 2)
			wire := gjson.ParseBytes(upstream.bodies[1])
			require.False(t, wire.Get("previous_response_id").Exists())
			require.Equal(t, tc.wantPreviousUser, strings.Contains(string(upstream.bodies[1]), "earlier question"))
			calls := wire.Get(`input.#(type=="function_call")#`).Array()
			outputs := wire.Get(`input.#(type=="function_call_output")#`).Array()
			if tc.unmatched {
				require.Empty(t, calls)
				require.Empty(t, outputs)
			} else {
				require.Len(t, calls, 1)
				require.Len(t, outputs, 1)
			}
		})
	}
}
