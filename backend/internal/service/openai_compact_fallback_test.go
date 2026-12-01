package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type compactFallbackFixtureBody struct {
	*strings.Reader
	closed int
}

func (b *compactFallbackFixtureBody) Close() error {
	b.closed++
	return nil
}

type compactFallbackFixtureUpstream struct {
	httpUpstreamRecorder
	beforeAttempt func(int, *http.Request, string, int64, int)
}

func (u *compactFallbackFixtureUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	u.beforeAttempt(len(u.requests), req, proxy, id, concurrency)
	return u.httpUpstreamRecorder.Do(req, proxy, id, concurrency)
}

func TestOpenAICompactFallbackRejectsIneligibleTarget(t *testing.T) {
	const requested = "gpt-5.4"
	body := []byte(`{"model":"gpt-5.4","service_tier":"priority","input":[{"type":"compaction_trigger"}]}`)
	failure := []byte(`{"error":{"code":"model_not_found"}}`)
	for _, tc := range []struct {
		name, platform, typ, model, tierAction string
		want                                   bool
	}{
		{"eligible", PlatformOpenAI, AccountTypeAPIKey, "gpt-5.4-eligible", BetaPolicyActionBlock, true},
		{"policy blocked", PlatformOpenAI, AccountTypeAPIKey, "not-allowed", BetaPolicyActionBlock, false},
		{"policy would strip tier", PlatformOpenAI, AccountTypeAPIKey, "not-allowed", BetaPolicyActionFilter, false},
		{"retired subscription model", PlatformOpenAI, AccountTypeOAuth, "gpt-5.5", BetaPolicyActionPass, false},
		{"other platform", PlatformGrok, AccountTypeAPIKey, "gpt-5.4-eligible", BetaPolicyActionPass, false},
		{"not an image route", PlatformOpenAI, AccountTypeAPIKey, "gpt-image-2", BetaPolicyActionPass, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newOpenAIGatewayServiceWithSettings(t, &OpenAIFastPolicySettings{
				Rules: []OpenAIFastPolicyRule{{
					ServiceTier: OpenAIFastTierPriority, Scope: BetaPolicyScopeAll,
					Action: BetaPolicyActionPass, ModelWhitelist: []string{requested, "gpt-5.4-eligible"},
					FallbackAction: tc.tierAction,
				}},
			})
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			account := &Account{Platform: tc.platform, Type: tc.typ, Credentials: map[string]any{
				"compact_model_mapping": map[string]any{requested: tc.model},
			}}
			retry, model := s.prepareOpenAICompactFallbackRetry(c.Request.Context(), c, account, requested, body, http.StatusBadRequest, failure, false)
			if tc.want {
				require.Equal(t, tc.model, model)
				require.Equal(t, "priority", gjson.GetBytes(retry, "service_tier").String())
			} else {
				require.Empty(t, model)
				require.Nil(t, retry)
			}
		})
	}
}

func TestOpenAICompactFallbackChannelRestriction(t *testing.T) {
	const requested = "gpt-5.4"
	const fallback = "gpt-5.4-compact-fixture"
	body := []byte(`{"model":"` + requested + `","input":[{"type":"compaction_trigger"}]}`)
	failure := []byte(`{"error":{"code":"model_not_found"}}`)
	account := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"compact_model_mapping": map[string]any{requested: fallback},
	}}
	for _, tc := range []struct {
		name, source string
		pricedModels []string
		wantRetry    bool
	}{
		{"upstream-priced fallback is restricted", BillingModelSourceUpstream, []string{requested}, false},
		{"upstream-priced fallback is allowed", BillingModelSourceUpstream, []string{requested, fallback}, true},
		{"requested-priced model remains allowed", BillingModelSourceRequested, []string{requested}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const groupID = int64(52)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			id := groupID
			c.Set("api_key", &APIKey{GroupID: &id})
			s := &OpenAIGatewayService{channelService: newOpenAIImageGenerationControlChannelService(groupID, &Channel{
				ID:                 1,
				Status:             StatusActive,
				RestrictModels:     true,
				BillingModelSource: tc.source,
				ModelPricing:       []ChannelModelPricing{{Platform: PlatformOpenAI, Models: tc.pricedModels}},
			})}
			retry, model := s.prepareOpenAICompactFallbackRetry(c.Request.Context(), c, account, requested, body, http.StatusBadRequest, failure, false)
			if tc.wantRetry {
				require.Equal(t, fallback, model)
				require.Equal(t, fallback, gjson.GetBytes(retry, "model").String())
			} else {
				require.Empty(t, model)
				require.Nil(t, retry)
			}
		})
	}
}

func TestOpenAICompactFallbackWithRejectedFieldRecovery(t *testing.T) {
	const requested = "gpt-5.4"
	const fallback = "gpt-5.4-compact-fixture"
	const payload = `{"model":"` + requested + `","stream":false,"input":[{"type":"compaction_trigger"}],"max_output_tokens":123}`
	const rejection = `{"error":{"code":"unknown_parameter","param":"max_output_tokens","message":"Unknown parameter: max_output_tokens"}}`
	const compact = "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","model":"failed-model","error":{"code":"context_length_exceeded"},"usage":{"input_tokens":999,"output_tokens":999}}}` + "\n\n"
	const success = `{"id":"resp_final","status":"completed","model":"` + fallback + `","output":[],"usage":{"input_tokens":23,"output_tokens":4}}`
	type attempt struct {
		id, payload, contentType string
		status                   int
	}
	const jsonType = "application/json"
	const eventType = "text/event-stream"
	repairAttempt := attempt{"rid_repair", rejection, jsonType, http.StatusBadRequest}
	compactAttempt := attempt{"rid_compact", compact, eventType, http.StatusOK}
	finalAttempt := attempt{"rid_final", success, jsonType, http.StatusOK}
	for _, passthrough := range []bool{false, true} {
		for _, compactFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("passthrough=%t/compact_first=%t", passthrough, compactFirst), func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				MarkOpenAINativeCompactionV2(c)
				account := &Account{
					ID: 52, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 2,
					Credentials: map[string]any{"api_key": "synthetic-not-a-credential", "compact_model_mapping": map[string]any{requested: fallback}},
					Extra:       map[string]any{"openai_passthrough": passthrough},
				}
				attempts := []attempt{repairAttempt, compactAttempt, finalAttempt}
				if compactFirst {
					attempts[0], attempts[1] = attempts[1], attempts[0]
				}
				bodies := make([]*compactFallbackFixtureBody, len(attempts))
				upstream := &compactFallbackFixtureUpstream{}
				for i, a := range attempts {
					bodies[i] = &compactFallbackFixtureBody{Reader: strings.NewReader(a.payload)}
					upstream.responses = append(upstream.responses, &http.Response{StatusCode: a.status,
						Header: http.Header{"Content-Type": {a.contentType}, "X-Request-Id": {a.id}}, Body: bodies[i]})
				}
				upstream.beforeAttempt = func(n int, req *http.Request, _ string, id int64, concurrency int) {
					require.Less(t, n, len(attempts))
					require.Equal(t, account.ID, id)
					require.Equal(t, account.Concurrency, concurrency)
					require.NoError(t, req.Context().Err())
					if n > 0 {
						require.Equal(t, 1, bodies[n-1].closed)
					}
				}
				s := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
				result, err := s.Forward(c.Request.Context(), c, account, []byte(payload))
				require.NoError(t, err)
				require.Len(t, upstream.bodies, 3)
				require.Equal(t, 1, bodies[2].closed)
				for i, wire := range upstream.bodies {
					require.True(t, HasCompactionTriggerInInput(wire))
					wantModel := requested
					wantTokenField := i == 0 || (i == 1 && compactFirst)
					if i == 2 || (i == 1 && compactFirst) {
						wantModel = fallback
					}
					require.Equal(t, wantModel, gjson.GetBytes(wire, "model").String())
					require.Equal(t, wantTokenField, gjson.GetBytes(wire, "max_output_tokens").Exists())
				}
				v, ok := c.Get(OpsUpstreamErrorsKey)
				require.True(t, ok)
				events := v.([]*OpsUpstreamErrorEvent)
				require.Len(t, events, 1, "only the Compact failure is attributed by the fallback")
				require.Equal(t, "compact_model_fallback", events[0].Reason)
				require.Equal(t, "rid_compact", events[0].UpstreamRequestID)
				require.Equal(t, "rid_final", result.RequestID)
				require.Equal(t, "rid_final", ObservedUpstreamResponseHeaders(c).Get("X-Request-Id"))
				require.Equal(t, fallback, ObservedUpstreamResponseModel(c))
				require.Equal(t, requested, result.Model)
				require.Equal(t, fallback, result.UpstreamModel)
				require.Equal(t, 23, result.Usage.InputTokens)
				require.Equal(t, 4, result.Usage.OutputTokens)
				require.Equal(t, "resp_final", gjson.GetBytes(rec.Body.Bytes(), "id").String())
				require.Equal(t, requested, gjson.GetBytes(rec.Body.Bytes(), "model").String())
			})
		}
	}
}

func TestOpenAICompactFallbackForward(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const requested = "gpt-5.4"
	const fallback = "gpt-5.4-compact-fixture"
	const nativePath = "/v1/responses"
	const legacyPath = "/v1/responses/compact"
	const nativeInput = `[{"type":"compaction_trigger","trigger":"manual"}]`
	const ordinaryInput = `[{"type":"message","role":"user","content":"compaction_trigger"}]`
	const unavailable = `{"error":{"code":"model_not_found","message":"The model is unavailable","echo":"fixture-secret"},"input":"fixture-private"}`
	const echo = `{"error":{"code":"invalid_request_error","message":"Invalid input"},"input":[{"message":"maximum context length; model not found","code":"model_not_found"}]}`
	const terminal = "event: response.failed\ndata: " + `{"type":"response.failed","response":{"status":"failed","model":"rejected-fixture-model","error":{"code":"context_length_exceeded","message":"input exceeds the context window: fixture-secret","param":"fixture-private"},"usage":{"input_tokens":999,"output_tokens":999},"echo":"fixture-secret"}}` + "\n\n"
	const success = `{"id":"resp_final","object":"response","status":"completed","model":"` + fallback + `","output":[],"usage":{"input_tokens":23,"output_tokens":4}}`
	for _, passthrough := range []bool{false, true} {
		t.Run(fmt.Sprintf("passthrough=%t", passthrough), func(t *testing.T) {
			for _, tc := range []struct {
				name, path, input, mapping, failure, action string
				status                                      int
				retry, exhausted                            bool
			}{
				{"HTTP 400", nativePath, nativeInput, fallback, unavailable, "", 400, true, false},
				{"HTTP 404", nativePath, nativeInput, fallback, unavailable, "", 404, true, false},
				{"buffered SSE", nativePath, nativeInput, fallback, terminal, "", 200, true, false},
				{"buffered SSE exhausted", nativePath, nativeInput, fallback, terminal, "", 200, true, true},
				{"legacy already mapped", legacyPath, ordinaryInput, fallback, terminal, "", 200, false, false},
				{"ordinary request", nativePath, ordinaryInput, fallback, unavailable, "", 400, false, false},
				{"ordinary request terminal context error", nativePath, ordinaryInput, fallback, terminal, "", 200, false, false},
				{"no mapping", nativePath, nativeInput, "", terminal, "", 200, false, false},
				{"same target", nativePath, nativeInput, requested, terminal, "", 200, false, false},
				{"echoed input", nativePath, nativeInput, fallback, echo, "", 400, false, false},
				{"capacity error is not a compact retry", nativePath, nativeInput, fallback, unavailable, "", 429, false, false},
				{"canceled client", nativePath, nativeInput, fallback, terminal, "cancel", 200, false, false},
				{"committed output", nativePath, nativeInput, fallback, terminal, "commit", 200, false, false},
				{"committed HTTP rejection", nativePath, nativeInput, fallback, unavailable, "commit", 400, false, false},
				{"committed keepalive", nativePath, nativeInput, fallback, terminal, "keepalive", 200, false, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					body := []byte(`{"model":"` + requested + `","stream":false,"instructions":"fixture-private","input":` + tc.input + `,"metadata":{"precision":9007199254740993}}`)
					c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil).WithContext(ctx)
					c.Request.Header.Set("x-codex-beta-features", "remote_compaction_v2,fixture")
					if ParseOpenAICompactionContext(body, c.Request.Header, tc.path).NativeResponses {
						MarkOpenAINativeCompactionV2(c)
					}
					if tc.action == "keepalive" {
						MarkOpenAICompactClientStream(c)
						defer StartOpenAICompactSSEKeepalive(c, time.Hour)()
						v, ok := c.Get(openAICompactSSEKeepaliveKey)
						require.True(t, ok)
						require.True(t, v.(*openAICompactSSEKeepalive).beat())
					}

					proxyID := int64(8)
					account := &Account{
						ID: 58, Name: "compact-fixture", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 3,
						Credentials: map[string]any{"api_key": "synthetic-not-a-credential"},
						Extra:       map[string]any{"openai_passthrough": passthrough},
						Proxy:       &Proxy{ID: proxyID, Protocol: "http", Host: "proxy.invalid", Port: 8080},
						ProxyID:     &proxyID,
					}
					if tc.mapping != "" {
						account.Credentials["compact_model_mapping"] = map[string]any{requested: tc.mapping}
					}
					failureType := "application/json"
					if tc.status == http.StatusOK {
						failureType = "text/event-stream"
					}
					first := &compactFallbackFixtureBody{Reader: strings.NewReader(tc.failure)}
					finalWire, finalType := success, "application/json"
					if tc.exhausted {
						finalWire, finalType = terminal, "text/event-stream"
					}
					final := &compactFallbackFixtureBody{Reader: strings.NewReader(finalWire)}
					finalHeaders := http.Header{"Content-Type": {finalType}, "X-Request-Id": {"rid_final"}}
					if tc.exhausted {
						finalHeaders.Set("ETag", `"sse-representation"`)
						finalHeaders.Set("Location", "https://provider-fixture.invalid/private")
					}
					upstream := &compactFallbackFixtureUpstream{httpUpstreamRecorder: httpUpstreamRecorder{responses: []*http.Response{
						{StatusCode: tc.status, Header: http.Header{"Content-Type": {failureType}, "X-Request-Id": {"rid_failed"}}, Body: first},
						{StatusCode: http.StatusOK, Header: finalHeaders, Body: final},
					}}}
					upstream.beforeAttempt = func(n int, req *http.Request, proxy string, id int64, concurrency int) {
						require.Equal(t, account.ID, id)
						require.Equal(t, account.Concurrency, concurrency)
						require.Equal(t, account.Proxy.URL(), proxy)
						require.Equal(t, tc.path, req.URL.Path)
						if n == 0 {
							switch tc.action {
							case "commit":
								c.Data(http.StatusAccepted, "text/plain", []byte("already written"))
							case "cancel":
								cancel()
							}
							return
						}
						require.True(t, tc.retry, "unexpected replay")
						require.Equal(t, 1, n)
						require.Equal(t, 1, first.closed, "the rejected body must close before replay")
						require.NotSame(t, upstream.requests[0], req)
						require.NoError(t, req.Context().Err())
						require.Equal(t, upstream.requests[0].Header, req.Header)
						require.Contains(t, req.Header.Get("x-codex-beta-features"), "remote_compaction_v2")
					}
					cfg := &config.Config{}
					cfg.Gateway.LogUpstreamErrorBody = tc.retry
					s := &OpenAIGatewayService{httpUpstream: upstream, cfg: cfg}
					result, err := s.Forward(ctx, c, account, body)
					require.Equal(t, 1, first.closed)
					var events []*OpsUpstreamErrorEvent
					if value, ok := c.Get(OpsUpstreamErrorsKey); ok {
						events, _ = value.([]*OpsUpstreamErrorEvent)
					}
					if !tc.retry {
						require.Error(t, err)
						require.Len(t, upstream.requests, 1)
						for _, event := range events {
							require.NotEqual(t, "compact_model_fallback", event.Reason)
						}
						if tc.action == "commit" {
							require.Equal(t, "already written", rec.Body.String())
						} else if tc.action == "keepalive" {
							require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.failed"))
						}
						return
					}
					require.Len(t, upstream.requests, 2)
					require.Equal(t, 1, final.closed)
					require.Equal(t, requested, gjson.GetBytes(upstream.bodies[0], "model").String())
					want, patchErr := sjson.SetBytes(upstream.bodies[0], "model", fallback)
					require.NoError(t, patchErr)
					require.Equal(t, string(want), string(upstream.bodies[1]))
					require.True(t, HasCompactionTriggerInInput(upstream.bodies[1]))
					require.Len(t, events, 1)
					require.Equal(t, "retry", events[0].Kind)
					require.Equal(t, "compact_model_fallback", events[0].Reason)
					require.Equal(t, "rid_failed", events[0].UpstreamRequestID)
					require.Equal(t, account.ID, events[0].AccountID)
					require.Equal(t, passthrough, events[0].Passthrough)
					require.Empty(t, events[0].Message+events[0].Detail+events[0].UpstreamResponseBody)
					if tc.exhausted {
						require.Error(t, err)
						require.Nil(t, result)
						require.Equal(t, http.StatusBadRequest, rec.Code)
						require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
						require.Equal(t, "rid_final", rec.Header().Get("X-Request-Id"))
						require.Empty(t, rec.Header().Get("ETag"))
						require.Empty(t, rec.Header().Get("Location"))
						require.JSONEq(t, `{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"The input exceeds the context window"}}`, rec.Body.String())
						require.NotContains(t, err.Error(), "fixture-secret")
						_, retryable := asOpenAICompactFallbackSignal(err)
						require.False(t, retryable, "exhausted fallback is not a retry signal")
						return
					}
					require.NoError(t, err)
					require.Equal(t, "rid_final", result.RequestID)
					require.Equal(t, "rid_final", ObservedUpstreamResponseHeaders(c).Get("X-Request-Id"))
					require.Equal(t, fallback, ObservedUpstreamResponseModel(c))
					require.Equal(t, requested, result.Model)
					require.Equal(t, fallback, result.UpstreamModel)
					require.Empty(t, result.BillingModel, "no override of the configured billing source")
					require.Equal(t, 23, result.Usage.InputTokens)
					require.Equal(t, 4, result.Usage.OutputTokens)
					require.Equal(t, requested, gjson.GetBytes(rec.Body.Bytes(), "model").String())
					require.Equal(t, "resp_final", gjson.GetBytes(rec.Body.Bytes(), "id").String())
					require.NotContains(t, rec.Body.String(), "fixture-secret")
				})
			}
		})
	}
}
