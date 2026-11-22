//go:build unit

package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokGatewayToolFreeCachePolicyWire(t *testing.T) {
	const model = "grok-4.5"
	// Probed billing fixtures copied from TestGrokFreeMessagesFunctionToolCacheRouteRequiresKnownFreeTier.
	probedFree := map[string]any{grokBillingExtraKey: map[string]any{
		"status_code":        http.StatusOK,
		"source":             "billing_probe",
		"monthly_updated_at": "2026-07-15T05:00:00Z",
	}}
	probedPaidOverStaleFree := map[string]any{
		grokBillingExtraKey: map[string]any{"plan": "SuperGrok", "status_code": http.StatusOK},
		grokQuotaSnapshotExtraKey: map[string]any{
			"headers_observed": true,
			"tokens":           map[string]any{"limit": int64(2_000_000)},
		},
	}
	for _, ingress := range []string{"responses", "chat/completions", "messages", "ws"} {
		t.Run(ingress, func(t *testing.T) {
			for _, tc := range []struct {
				name, tier, override string
				extra, probe         map[string]any
				apiKey, wantTools    bool
			}{
				{name: "known Basic", tier: "grok-basic", wantTools: true},
				{name: "probed Free billing", probe: probedFree, wantTools: true},
				{name: "probed Free billing against stale paid credential", tier: "supergrok", probe: probedFree},
				{name: "probed Paid overrides stale Free", tier: "free", probe: probedPaidOverStaleFree},
				{name: "paid", tier: "supergrok"},
				{name: "unknown"},
				{name: "API key remains unchanged", tier: "basic", apiKey: true},
				{name: "account opted out", tier: "free", extra: map[string]any{grokClientToolCacheOptInExtraKey: false}},
				{name: "invalid stored policy", tier: "free", override: "true", extra: map[string]any{grokClientToolCacheOptInExtraKey: "true"}},
				{name: "request opted out", tier: "free", override: "off", extra: map[string]any{grokClientToolCacheOptInExtraKey: true}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_cache_policy", 5)}
					_, c, svc, account := setupGrokCompactWire(t, upstream)
					if !tc.apiKey {
						account = grokChatBridgeTestAccount(account.ID)
						repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
							accountsByID: map[int64]*Account{account.ID: account},
						}}
						svc.grokTokenProvider = NewGrokTokenProvider(repo, nil)
					}
					account.Credentials["subscription_tier"] = tc.tier
					account.Extra = tc.extra
					for k, v := range tc.probe {
						if account.Extra == nil {
							account.Extra = map[string]any{}
						}
						account.Extra[k] = v
					}
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+ingress, nil)
					c.Request.Header.Set("session_id", "fixture-cache-session")
					if tc.override != "" {
						c.Request.Header.Set(grokClientToolCacheOptInHeader, tc.override)
					}
					ctx := c.Request.Context()
					var err error
					switch ingress {
					case "responses":
						body := []byte(`{"model":"grok-4.5","input":"hello","stream":true}`)
						_, err = svc.forwardGrokResponses(ctx, c, account, body, model, true, time.Now())
					case "chat/completions":
						body := []byte(`{"model":"grok-4.5","messages":[{"role":"user","content":"hello"}]}`)
						if tc.apiKey {
							upstream.resp = grokCompactWireReply(http.StatusOK, `{"model":"grok-4.5","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
						}
						_, err = svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
					case "messages":
						body := []byte(`{"model":"grok-4.5","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`)
						_, err = svc.ForwardAsAnthropic(ctx, c, account, body, "", "")
					case "ws":
						body := []byte(`{"type":"response.create","model":"grok-4.5","input":"hello"}`)
						identity, resolveErr := resolveGrokWSCacheIdentity(c, account, body, model)
						require.NoError(t, resolveErr)
						require.NotEmpty(t, identity)
						_, err = svc.proxyOpenAIWSHTTPBridgeTurn(ctx, c, account, "fixture-token", body, len(body), model, "", "", "", identity, 1, func([]byte) error { return nil })
					}
					require.NoError(t, err)
					require.Len(t, upstream.requests, 1)
					wire := gjson.ParseBytes(upstream.lastBody)
					if upstream.lastReq.URL.Path == grokChatRawEndpoint {
						require.False(t, wire.Get("prompt_cache_key").Exists())
					} else {
						identity := wire.Get("prompt_cache_key").String()
						require.NotEmpty(t, identity)
						require.Equal(t, identity, upstream.lastReq.Header.Get(grokConversationIDHeader))
					}
					require.Empty(t, upstream.lastReq.Header.Get(grokClientToolCacheOptInHeader))
					require.Equal(t, tc.wantTools, wire.Get("tools").Exists())
					if tc.wantTools {
						require.Equal(t, "none", wire.Get("tool_choice").String())
					} else {
						require.False(t, wire.Get("tool_choice").Exists())
					}
				})
			}
		})
	}
}

func TestGrokResponsesEscapedLiteCarrierRemovedAtEgress(t *testing.T) {
	const original = `{"model":"grok-4.5","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"input":[{"type":"additional_tools","tools":[{"type":"function","name":"lookup"},{"type":"function","name":"inspect","parameters":{"type":"object"}}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}]}`
	upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_lite_fixture", 5)}
	_, c, svc, account := setupGrokCompactWire(t, upstream)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(original))
	_, err := svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(original), "grok-4.5", true, time.Now())
	require.NoError(t, err)
	wire := gjson.ParseBytes(upstream.lastBody)
	require.Len(t, wire.Get("input").Array(), 1)
	require.Equal(t, "message", wire.Get("input.0.type").String())
	require.Len(t, wire.Get("tools").Array(), 2)
	require.Equal(t, "lookup", wire.Get("tools.0.name").String())
	require.Equal(t, "inspect", wire.Get("tools.1.name").String())
}
