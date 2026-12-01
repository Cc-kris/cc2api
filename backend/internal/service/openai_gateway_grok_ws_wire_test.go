//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const grokWSPrelude = `data: {"type":"response.created","response":{"id":"resp_fixture","model":"grok-4.5"}}` + "\n\n"

type grokWSIdleWireUpstream struct {
	HTTPUpstream
	client *http.Client
}

func (u grokWSIdleWireUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	// The fixture uses HTTP over net.Pipe. net/http still owns response body
	// reads, so canceling the request must interrupt a blocked read.
	fixtureReq := req.Clone(req.Context())
	fixtureReq.URL.Scheme = "http"
	return u.client.Do(fixtureReq)
}

func TestGrokWSIngressHTTPBridgeIdle(t *testing.T) {
	const delta = `data: {"type":"response.output_text.delta","delta":"fixture partial text"}` + "\n\n"
	for _, tc := range []struct {
		name              string
		configuredSeconds int
		wantIdle          time.Duration
		sendDelta         bool
	}{
		{name: "before first output", configuredSeconds: 1, wantIdle: time.Second},
		{name: "after partial output", wantIdle: 180 * time.Second, sendDelta: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				svc, _, account := newInProcessIngressFixture(t, &openAIWSCaptureConn{})
				svc.cfg.Gateway.StreamDataIntervalTimeout = tc.configuredSeconds
				account.Platform = PlatformGrok
				account.Credentials["base_url"] = "https://api.x.ai/v1"
				upstreamCanceled := make(chan struct{})
				fixtureDone := make(chan struct{})
				defer close(fixtureDone)
				upstream := newInProcessIngressClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, grokWSPrelude)
					if tc.sendDelta {
						_, _ = io.WriteString(w, delta)
					}
					w.(http.Flusher).Flush()
					select {
					case <-r.Context().Done():
						close(upstreamCanceled)
					case <-fixtureDone:
					}
				}))
				svc.httpUpstream = grokWSIdleWireUpstream{client: upstream}
				bridgeDone := make(chan error, 1)
				client := dialInProcessIngress(t, inProcessIngressHandler(svc, account, func(*gin.Context) *OpenAIWSIngressHooks { return nil }, bridgeDone))
				ctx, cancel := context.WithTimeout(context.Background(), tc.wantIdle+2*time.Second)
				defer cancel()
				started := time.Now()

				require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"grok-4.5","input":"fixture"}`)))
				if tc.sendDelta {
					_, frame, err := client.Read(ctx)
					require.NoError(t, err)
					require.Equal(t, "response.created", gjson.GetBytes(frame, "type").String())
					_, frame, err = client.Read(ctx)
					require.NoError(t, err)
					require.Equal(t, "response.output_text.delta", gjson.GetBytes(frame, "type").String())
					require.Equal(t, "fixture partial text", gjson.GetBytes(frame, "delta").String())
				}

				_, frame, err := client.Read(ctx)
				require.Error(t, err)
				require.Empty(t, frame, "idle must not emit a synthetic completion or a buffered prelude")
				require.Equal(t, tc.wantIdle, time.Since(started))
				select {
				case err := <-bridgeDone:
					var failure *UpstreamFailoverError
					if tc.sendDelta {
						var turnErr *openAIWSIngressTurnError
						require.ErrorAs(t, err, &turnErr)
						require.True(t, turnErr.wroteDownstream)
						require.ErrorIs(t, err, errGrokBridgeIdleTimeout)
						require.NotErrorAs(t, err, &failure)
						require.False(t, IsOpenAIWSSilentRetrySafe(err))
					} else {
						require.ErrorAs(t, err, &failure)
						require.Equal(t, http.StatusBadGateway, failure.StatusCode)
						require.Equal(t, GatewayFailureReasonPreOutput, failure.Reason)
						require.True(t, failure.SameAccountRetryBudgetExhausted)
						require.True(t, IsOpenAIWSSilentRetrySafe(err))
					}
				case <-ctx.Done():
					t.Fatal("WebSocket ingress did not return after the upstream deadline")
				}
				select {
				case <-upstreamCanceled:
				case <-ctx.Done():
					t.Fatal("timed-out bridge did not cancel the upstream request")
				}
			})
		})
	}
}

func TestGrokWSHTTPBridgeUsesDefaultBaseURLMode(t *testing.T) {
	for _, tc := range []struct{ name, pin, want string }{
		{"global region", "", xai.DefaultUSWest2BaseURL},
		{"account pin", xai.DefaultEUWest1BaseURL, xai.DefaultEUWest1BaseURL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: grokWSWireReply(t16GrokResponsesSSE("", "grok-4.5"))}
			_, c, svc, account := setupGrokCompactWire(t, upstream)
			account.Credentials["base_url"] = tc.pin
			svc.settingService = NewSettingService(&grokMappingSettingsRepo{settingUpdateRepoStub: settingUpdateRepoStub{values: map[string]string{
				SettingKeyGrokDefaultBaseURLMode: GrokDefaultBaseURLModeUSWest2,
			}}}, svc.cfg)
			payload := []byte(`{"type":"response.create","model":"grok-4.5","input":"fixture"}`)
			_, err := svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", payload, len(payload), "grok-4.5", "", "", "", "", 1, func([]byte) error { return nil })
			require.NoError(t, err)
			require.Len(t, upstream.requests, 1)
			require.Equal(t, tc.want+"/responses", upstream.lastReq.URL.String())
			require.Empty(t, upstream.lastReq.Header.Get("X-Grok-Client-Version"))
		})
	}
}

func TestGrokWSHTTPBridgeFirstTurnRequiresTerminal(t *testing.T) {
	const complete = `data: {"type":"response.completed","response":{"id":"resp_fixture","status":"completed","usage":{"input_tokens":12,"output_tokens":3}}}` + "\n\n"
	const content = `data: {"type":"response.output_text.delta","delta":"live content"}` + "\n\n"
	for _, tc := range []struct {
		name, wire string
		writes     int
		failover   bool
	}{
		{"done before real terminal", grokWSPrelude + "data: [DONE]\n\n" + complete, 0, true},
		{"prelude only truncated", grokWSPrelude, 0, true},
		{"real terminal", grokWSPrelude + complete + "data: [DONE]\n\n", 2, false},
		{"truncated after live content", grokWSPrelude + content, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: grokWSWireReply(tc.wire)}
			_, c, svc, account := setupGrokCompactWire(t, upstream)
			payload := []byte(`{"type":"response.create","model":"grok-4.5","input":"hi"}`)
			writes := 0
			result, err := svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", payload, len(payload), "grok-4.5", "", "", "", "", 1, func([]byte) error { writes++; return nil })
			require.Equal(t, tc.writes, writes)
			require.Len(t, upstream.requests, 1)
			if tc.failover {
				var failure *UpstreamFailoverError
				require.ErrorAs(t, err, &failure)
				require.Nil(t, result)
				_, state := openAIWSHTTPBridgeToolStateFromContext(c)
				require.False(t, state)
				return
			}
			if tc.name == "real terminal" {
				require.NoError(t, err)
				require.Equal(t, 12, result.Usage.InputTokens)
				require.Equal(t, "response.completed", result.UpstreamTerminalEvent)
			} else {
				require.ErrorContains(t, err, "ended before terminal")
				var failure *UpstreamFailoverError
				require.NotErrorAs(t, err, &failure)
			}
		})
	}
}

func TestGrokWSHTTPBridgeInheritsAndClearsNamespaceTools(t *testing.T) {
	const complete = `data: {"type":"response.completed","response":{"id":"resp_fixture","status":"completed","output":[{"type":"function_call","id":"fc_fixture","call_id":"call_fixture","name":"observation__lookup","arguments":"{}","future":{"keep":true}}]}}` + "\n\n"
	upstream := &httpUpstreamRecorder{responses: []*http.Response{grokWSWireReply(complete), grokWSWireReply(complete), grokWSWireReply(complete), grokWSWireReply(complete)}}
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	for i, request := range []string{
		`{"type":"response.create","model":"grok-4.5","input":"first","tools":[{"type":"namespace","name":"observation","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}]}`,
		`{"type":"response.create","model":"grok-4.5","input":[{"type":"function_call","name":"lookup","namespace":"observation","call_id":"call_fixture","arguments":"{}"}],"tool_choice":{"type":"function","name":"lookup","namespace":"observation"}}`,
		`{"type":"response.create","model":"grok-4.5","input":"clear","tools":[]}`,
		`{"type":"response.create","model":"grok-4.5","input":"remain clear"}`,
	} {
		var client [][]byte
		payload := []byte(request)
		result, err := svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", payload, len(payload), "grok-4.5", "", "", "", "", i+1, func(event []byte) error { client = append(client, event); return nil })
		require.NoError(t, err, "turn %d", i+1)
		require.Len(t, client, 1)
		wire := gjson.ParseBytes(upstream.lastBody)
		output := gjson.GetBytes(client[0], "response.output.0")
		require.True(t, output.Get("future.keep").Bool())
		if i < 2 {
			require.Equal(t, "observation__lookup", wire.Get("tools.0.name").String())
			require.Equal(t, "lookup", output.Get("name").String())
			require.Equal(t, "observation", output.Get("namespace").String())
			require.Equal(t, "observation", gjson.GetBytes(result.wsReplayInput[0], "namespace").String())
			if i == 1 {
				require.Equal(t, "observation__lookup", wire.Get("input.0.name").String())
				require.Equal(t, "observation__lookup", wire.Get("tool_choice.name").String())
			}
		} else {
			require.Zero(t, wire.Get("tools.#").Int())
			require.Equal(t, "observation__lookup", output.Get("name").String())
			require.False(t, output.Get("namespace").Exists())
		}
	}
}

func TestGrokWSHTTPBridgePromotesAndDeduplicatesLiteCarrier(t *testing.T) {
	const complete = `data: {"type":"response.completed","response":{"id":"resp_carrier","status":"completed"}}` + "\n\n"
	upstream := &httpUpstreamRecorder{responses: []*http.Response{grokWSWireReply(complete), grokWSWireReply(complete)}}
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	for i, request := range []string{
		`{"type":"response.create","model":"grok-4.5","tools":[{"type":"function","name":"lookup","description":"top level"}],"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup","description":"carrier duplicate"},{"type":"function","name":"inspect","parameters":{"type":"object"}}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"first"}]}]}`,
		`{"type":"response.create","model":"grok-4.5","input":"second"}`,
	} {
		payload := []byte(request)
		_, err := svc.proxyOpenAIWSHTTPBridgeTurn(c.Request.Context(), c, account, "fixture-token", payload, len(payload), "grok-4.5", "", "", "", "", i+1, func([]byte) error { return nil })
		require.NoError(t, err)
		require.Len(t, upstream.requests, i+1)
		wire := gjson.ParseBytes(upstream.lastBody)
		if i == 0 {
			require.Len(t, wire.Get("input").Array(), 1, "the private carrier must not reach the upstream")
			require.Equal(t, "message", wire.Get("input.0.type").String())
			require.Equal(t, "first", wire.Get("input.0.content.0.text").String())
		} else {
			require.Equal(t, "second", wire.Get("input").String())
		}
		require.Len(t, wire.Get("tools").Array(), 2)
		require.Equal(t, "lookup", wire.Get("tools.0.name").String())
		require.Equal(t, "top level", wire.Get("tools.0.description").String())
		require.Equal(t, "inspect", wire.Get("tools.1.name").String())
		require.Equal(t, "object", wire.Get("tools.1.parameters.type").String())
	}
}

func grokWSWireReply(wire string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(wire))}
}
