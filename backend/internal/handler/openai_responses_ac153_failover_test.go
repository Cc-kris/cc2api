package handler

import (
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// AC153: exercise actual handler-driven account switching, not two manually
// dispatched Forward calls. Each attempt must start from the same client body.
func TestOpenAIResponses_AC153AccountSwitchPreservesToolContinuationBytes(t *testing.T) {
	const (
		firstID    = int64(7601)
		secondID   = int64(7602)
		client     = "gpt-5.4"
		mappedA    = "gpt-5.4-mini"
		mappedB    = "gpt-5.3-codex"
		failBody   = `{"error":{"type":"rate_limit_error","message":"fixture rejected attempt"}}`
		completion = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_fixture_accepted\",\"status\":\"completed\",\"usage\":{\"input_tokens\":17,\"output_tokens\":5}}}\n\n"
	)

	for _, tc := range []struct{ name, firstMap, nextMap string }{
		{"same mapping", mappedA, mappedA},
		{"mapping to mapping", mappedA, mappedB},
		{"mapping to none", mappedA, ""},
		{"none to mapping", "", mappedB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newAccount := func(id int64, priority int, mapping string) service.Account {
				credentials := map[string]any{"api_key": "fixture-api-key", "base_url": "https://ac153.example.invalid"}
				if mapping != "" {
					credentials["model_mapping"] = map[string]any{client: mapping}
				}
				return service.Account{
					ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Credentials: credentials,
				}
			}
			body := `{"model" : "gpt-5.4", "stream":true, "instructions":"fixture continuation", "input":[` +
				`{"type":"function_call", "call_id":"call_fixture", "name":"local_lookup", "arguments":"{\"id\":9007199254740993}"},` +
				`{"type":"function_call_output", "call_id":"call_fixture", "output":"保留原字节 \/ ` + strings.Repeat("x", 96<<10) + `"}],` +
				`"store":false, "fixture_number":1.2300e-4}`
			wantBody := func(mapping string) []byte {
				if mapping == "" {
					return []byte(body)
				}
				return []byte(strings.Replace(body, `"gpt-5.4"`, `"`+mapping+`"`, 1))
			}
			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				firstID:  {{status: http.StatusTooManyRequests, body: failBody}},
				secondID: {{body: completion}},
			})
			h := newOpenAINoAccountTestHandler(t, []service.Account{
				newAccount(firstID, 0, tc.firstMap), newAccount(secondID, 1, tc.nextMap),
			}, upstream)
			c, rec := newOpenAINoAccountTestContext("/openai/v1/responses", body)

			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Contains(t, rec.Body.String(), "resp_fixture_accepted")
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: response.completed"))
			require.NotContains(t, rec.Body.String(), "fixture rejected attempt")
			require.Len(t, upstream.requests, 2)
			for i, want := range []struct {
				accountID int64
				mapping   string
			}{{firstID, tc.firstMap}, {secondID, tc.nextMap}} {
				request := upstream.requests[i]
				require.Equal(t, want.accountID, request.accountID)
				require.Equal(t, "/v1/responses", request.path)
				require.True(t, string(request.body) == string(wantBody(want.mapping)),
					"attempt %d wire body differs from the original other than its account mapping", i+1)
			}
			_, cached := c.Get(service.OpenAIParsedRequestBodyKey)
			require.False(t, cached, "successful forwarding must not retain the parsed request map")
		})
	}
}
