package service

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise the legacy native ctx_pool branch over actual in-memory WebSockets
// on both legs. Wait for the client to receive the delta before releasing the
// failure in the committed case, rather than guessing when the write happened.
func TestOpenAIWSCtxPoolIngressStructuredAccessState(t *testing.T) {
	const host = "t51-ws-access.invalid"
	const origin = "http://" + host
	const token = "fixture-t51-ws-token"
	const marker = "fixture private provider observation"
	const structured = `{"type":"response.failed","response":{"id":"resp_access_fixture","status":"failed","error":{"code":"workspace_suspended","message":"` + marker + `"}}}`
	const ordinary = `{"type":"response.failed","response":{"id":"resp_access_fixture","status":"failed","error":{"code":"unknown_parameter","message":"Unknown parameter: workspace suspended"}},"echo":{"code":"workspace_suspended"}}`
	const delta = `{"type":"response.output_text.delta","response_id":"resp_access_fixture","delta":"accepted prefix"}`

	for _, tc := range []struct {
		name        string
		payload     string
		commit      bool
		wantAccount bool
	}{
		{"structured_before_output", structured, false, true},
		{"echoed_code_before_output", ordinary, false, false},
		{"structured_after_output", structured, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			committed := make(chan struct{})
			wireErr := make(chan error, 1)
			var upstreamHits atomic.Int32
			upstream := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstreamHits.Add(1)
				if r.Header.Get("Authorization") != "Bearer "+token {
					wireErr <- errors.New("incorrect fixture authorization header")
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					wireErr <- err
					return
				}
				defer conn.CloseNow()
				kind, message, err := conn.Read(ctx)
				if err != nil {
					wireErr <- err
					return
				}
				if kind != coderws.MessageText || gjson.GetBytes(message, "type").String() != "response.create" ||
					gjson.GetBytes(message, "model").String() != "gpt-5" || gjson.GetBytes(message, "input").String() != "fixture hello" {
					wireErr <- errors.New("incorrect fixture response.create")
					return
				}
				if tc.commit {
					if err := conn.Write(ctx, coderws.MessageText, []byte(delta)); err != nil {
						wireErr <- err
						return
					}
					select {
					case <-committed:
					case <-ctx.Done():
						wireErr <- ctx.Err()
						return
					}
				}
				wireErr <- conn.Write(ctx, coderws.MessageText, []byte(tc.payload))
			}))
			transport := upstream.Client().Transport
			upstreamClient := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.Host != host || r.URL.String() != origin+"/v1/responses" {
					return nil, errors.New("unexpected upstream WS fixture request")
				}
				return transport.RoundTrip(r)
			})}

			cfg := &config.Config{}
			cfg.Security.URLAllowlist.AllowInsecureHTTP = true
			cfg.Gateway.OpenAIWS.Enabled = true
			cfg.Gateway.OpenAIWS.APIKeyEnabled = true
			cfg.Gateway.OpenAIWS.ResponsesWebsocketsV2 = true
			cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
			cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
			cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
			cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
			cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 4
			cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3
			pool := newOpenAIWSConnPoolWithHTTPClient(cfg, upstreamClient)
			t.Cleanup(pool.Close)
			repo := &openAIHTTPAccessStateRepo{}
			svc := &OpenAIGatewayService{cfg: cfg, openaiWSPool: pool, toolCorrector: NewCodexToolCorrector(), rateLimitService: &RateLimitService{accountRepo: repo}}
			svc.rateLimitService.SetAccountRuntimeBlocker(svc)
			account := &Account{ID: 13501, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
				Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": token, "base_url": origin},
				Extra: map[string]any{"responses_websockets_v2_enabled": true}}

			type ingressResult struct {
				err    error
				events []*OpsUpstreamErrorEvent
			}
			done := make(chan ingressResult, 1)
			client := dialFastPolicyIngress(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := coderws.Accept(w, r, nil)
				if err != nil {
					done <- ingressResult{err: err}
					return
				}
				defer conn.CloseNow()
				_, first, err := conn.Read(ctx)
				if err != nil {
					done <- ingressResult{err: err}
					return
				}
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = r
				err = svc.ProxyResponsesWebSocketFromClient(ctx, c, conn, account, token, first, nil)
				raw, _ := c.Get(OpsUpstreamErrorsKey)
				events, _ := raw.([]*OpsUpstreamErrorEvent)
				done <- ingressResult{err: err, events: events}
				_ = conn.Close(coderws.StatusNormalClosure, "fixture ended")
			}))
			require.NoError(t, client.Write(ctx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5","input":"fixture hello"}`)))
			if tc.commit {
				kind, got, err := client.Read(ctx)
				require.NoError(t, err)
				require.Equal(t, coderws.MessageText, kind)
				require.Equal(t, "response.output_text.delta", gjson.GetBytes(got, "type").String())
				require.Equal(t, "accepted prefix", gjson.GetBytes(got, "delta").String())
				close(committed)
			}
			kind, terminal, err := client.Read(ctx)
			if err == nil {
				// Close the session after the observed terminal, including on a
				// failing baseline, so the forwarder can report its outcome.
				require.NoError(t, client.Close(coderws.StatusNormalClosure, "fixture received terminal"))
			}
			var result ingressResult
			select {
			case result = <-done:
			case <-ctx.Done():
				t.Fatal("WS ingress did not finish")
			}
			select {
			case err := <-wireErr:
				require.NoError(t, err)
			case <-ctx.Done():
				t.Fatal("no upstream terminal write result")
			}
			require.Equal(t, int32(1), upstreamHits.Load())
			var failover *UpstreamFailoverError
			if tc.wantAccount {
				require.ErrorAs(t, result.err, &failover, "upstream terminal was relayed instead of account failover: %s", terminal)
				require.Equal(t, coderws.StatusNormalClosure, coderws.CloseStatus(err))
				require.Empty(t, terminal)
				require.Equal(t, http.StatusForbidden, failover.StatusCode)
				require.Equal(t, GatewayFailureScopeAccount, failover.Scope)
				require.Equal(t, openAIHTTPAccessStateReason, failover.Reason)
				require.False(t, failover.RetryableOnSameAccount)
				require.False(t, failover.SafeToFailoverAfterWrite)
				require.True(t, IsOpenAIWSSilentRetrySafe(result.err))
				require.False(t, isOpenAIWSIngressTurnRetryable(result.err))
				require.False(t, IsOpenAIWSHTTPFallbackSafe(result.err))
				require.NotContains(t, strings.Join([]string{result.err.Error(), failover.ClientMessage, string(failover.ResponseBody)}, " "), marker)
				require.Equal(t, []int64{account.ID}, repo.ids)
				require.Equal(t, []string{openAIHTTPAccessStateMessage}, repo.messages)
				require.True(t, svc.isOpenAIAccountRuntimeBlocked(account))
				require.Len(t, result.events, 1)
				require.Equal(t, account.ID, result.events[0].AccountID)
				require.Equal(t, http.StatusForbidden, result.events[0].UpstreamStatusCode)
				require.Equal(t, "failover", result.events[0].Kind)
				require.Equal(t, openAIHTTPAccessStateMessage, result.events[0].Message)
				require.Empty(t, result.events[0].Detail)
				return
			}
			require.NoError(t, err)
			require.Equal(t, coderws.MessageText, kind)
			require.Equal(t, "response.failed", gjson.GetBytes(terminal, "type").String())
			require.Equal(t, gjson.Get(tc.payload, "response.error.code").String(), gjson.GetBytes(terminal, "response.error.code").String())
			require.NoError(t, result.err)
			require.Empty(t, result.events)
			require.Empty(t, repo.ids)
			require.False(t, svc.isOpenAIAccountRuntimeBlocked(account))
		})
	}
}
