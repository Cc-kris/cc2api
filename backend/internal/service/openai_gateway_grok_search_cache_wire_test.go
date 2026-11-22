//go:build unit

package service

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Check the converted tool declarations on the actual Grok egress. Explicit
// none must survive conversion and must not turn a client search function into
// a native search tool; the cache route may still add passive declarations.
func TestGrokSearchCacheFunctionConversionAcrossIngress(t *testing.T) {
	const model = "grok-4.5"
	for _, ingress := range []string{"responses", "chat/completions", "messages", "ws"} {
		for _, choice := range []string{"auto", "none"} {
			t.Run(ingress+"/"+choice, func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_search_cache", 5)}
				_, c, svc, seed := setupGrokCompactWire(t, upstream)
				account := grokChatBridgeTestAccount(seed.ID)
				account.Credentials["subscription_tier"] = "free"
				repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
					accountsByID: map[int64]*Account{account.ID: account},
				}}
				svc.grokTokenProvider = NewGrokTokenProvider(repo, nil)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+ingress, nil)
				c.Request.Header.Set("session_id", "fixture-search-cache")
				ctx := c.Request.Context()

				var err error
				switch ingress {
				case "responses", "ws":
					body := []byte(fmt.Sprintf(`{"model":"grok-4.5","input":"hello","stream":true,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}},{"type":"function","name":"web_search","parameters":{"type":"object"}},{"type":"web_search"}],"tool_choice":%q}`, choice))
					if ingress == "responses" {
						_, err = svc.forwardGrokResponses(ctx, c, account, body, model, true, time.Now())
					} else {
						body = append([]byte(`{"type":"response.create",`), body[1:]...)
						identity, resolveErr := resolveGrokWSCacheIdentity(c, account, body, model)
						require.NoError(t, resolveErr)
						require.NotEmpty(t, identity)
						_, err = svc.proxyOpenAIWSHTTPBridgeTurn(ctx, c, account, "fixture-token", body, len(body), model, "", "", "", identity, 1, func([]byte) error { return nil })
					}
				case "chat/completions":
					body := []byte(fmt.Sprintf(`{"model":"grok-4.5","messages":[{"role":"user","content":"hello"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}},{"type":"function","function":{"name":"web_search","parameters":{"type":"object"}}}],"tool_choice":%q}`, choice))
					_, err = svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
				case "messages":
					body := []byte(fmt.Sprintf(`{"model":"grok-4.5","max_tokens":64,"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}},{"name":"web_search","input_schema":{"type":"object"}}],"tool_choice":{"type":%q}}`, choice))
					_, err = svc.ForwardAsAnthropic(ctx, c, account, body, "", "")
				}
				require.NoError(t, err)
				require.Len(t, upstream.requests, 1)
				require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/responses"))
				wire := gjson.ParseBytes(upstream.lastBody)
				tools := wire.Get("tools").Array()
				require.Len(t, tools, 3, "the search function/native duplicate must not increase the tool count")
				require.Equal(t, "function", tools[0].Get("type").String())
				require.Equal(t, "lookup", tools[0].Get("name").String())
				require.Equal(t, "object", tools[0].Get("parameters.type").String())
				if choice == "none" {
					require.Equal(t, "none", wire.Get("tool_choice").String())
					require.Equal(t, "function", tools[1].Get("type").String())
					require.Equal(t, "web_search", tools[1].Get("name").String())
				} else {
					require.Equal(t, "web_search", tools[1].Get("type").String())
					require.False(t, tools[1].Get("name").Exists())
				}
				require.Equal(t, "x_search", tools[2].Get("type").String())
			})
		}
	}
}
