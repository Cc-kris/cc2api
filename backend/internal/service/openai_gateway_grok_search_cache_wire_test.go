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
// none preserves the declared tools without cache routing augmentation.
func TestGrokSearchCacheFunctionConversionAcrossIngress(t *testing.T) {
	const model = "grok-4.5"
	for _, ingress := range []string{"responses", "chat/completions", "messages", "ws"} {
		for _, tc := range []struct {
			name, choice, tier string
			withClientSearch   bool
			wantToolCount      int
		}{
			{"auto", "auto", "free", true, 3},
			{"none", "none", "free", true, 2},
			{"none_custom_function", "none", "free", false, 1},
			{"none_custom_function_paid", "none", "supergrok", false, 1},
		} {
			t.Run(ingress+"/"+tc.name, func(t *testing.T) {
				upstream := &httpUpstreamRecorder{resp: grokChatBridgeCompletedResponse("resp_search_cache", 5)}
				_, c, svc, seed := setupGrokCompactWire(t, upstream)
				account := grokChatBridgeTestAccount(seed.ID)
				account.Credentials["subscription_tier"] = tc.tier
				repo := &grokQuotaAccountRepo{mockAccountRepoForPlatform: &mockAccountRepoForPlatform{
					accountsByID: map[int64]*Account{account.ID: account},
				}}
				svc.grokTokenProvider = NewGrokTokenProvider(repo, nil)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/"+ingress, nil)
				c.Request.Header.Set("session_id", "fixture-search-cache")
				ctx := c.Request.Context()

				var err error
				var searchTools string
				switch ingress {
				case "responses", "ws":
					if tc.withClientSearch {
						searchTools = `,{"type":"function","name":"web_search","parameters":{"type":"object"}}`
						if tc.choice == "auto" {
							searchTools += `,{"type":"web_search"}`
						}
					}
					body := []byte(fmt.Sprintf(`{"model":"grok-4.5","input":"hello","stream":true,"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}%s],"tool_choice":%q}`, searchTools, tc.choice))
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
					if tc.withClientSearch {
						searchTools = `,{"type":"function","function":{"name":"web_search","parameters":{"type":"object"}}}`
					}
					body := []byte(fmt.Sprintf(`{"model":"grok-4.5","messages":[{"role":"user","content":"hello"}],"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}%s],"tool_choice":%q}`, searchTools, tc.choice))
					_, err = svc.ForwardAsChatCompletions(ctx, c, account, body, "", "")
				case "messages":
					if tc.withClientSearch {
						searchTools = `,{"name":"web_search","input_schema":{"type":"object"}}`
					}
					body := []byte(fmt.Sprintf(`{"model":"grok-4.5","max_tokens":64,"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}%s],"tool_choice":{"type":%q}}`, searchTools, tc.choice))
					_, err = svc.ForwardAsAnthropic(ctx, c, account, body, "", "")
				}
				require.NoError(t, err)
				require.Len(t, upstream.requests, 1)
				require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/responses"))
				wire := gjson.ParseBytes(upstream.lastBody)
				tools := wire.Get("tools").Array()
				require.Len(t, tools, tc.wantToolCount)
				require.Equal(t, "function", tools[0].Get("type").String())
				require.Equal(t, "lookup", tools[0].Get("name").String())
				require.Equal(t, "object", tools[0].Get("parameters.type").String())
				if tc.choice == "none" {
					require.Equal(t, "none", wire.Get("tool_choice").String())
				}
				if tc.choice == "none" {
					if tc.withClientSearch {
						require.Equal(t, "function", tools[1].Get("type").String())
						require.Equal(t, "web_search", tools[1].Get("name").String())
					}
					return
				}
				require.Equal(t, "web_search", tools[1].Get("type").String())
				require.False(t, tools[1].Get("name").Exists())
				require.Equal(t, "x_search", tools[2].Get("type").String())
			})
		}
	}
}
