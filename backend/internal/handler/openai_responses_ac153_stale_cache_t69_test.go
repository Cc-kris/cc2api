package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// V06-T69 / AC153: a parsed request map left on the gin context before the
// handler runs must never be sent on any attempt. Each attempt has to start from
// the caller's bytes plus its own account mapping, not from a stale decoded graph.
func TestOpenAIResponses_AC153T69StaleParsedCacheNeverLeaksAcrossAttempts(t *testing.T) {
	const (
		firstID    = int64(7901)
		secondID   = int64(7902)
		client     = "gpt-5.4"
		mappedA    = "gpt-5.4-mini"
		mappedB    = "gpt-5.3-codex"
		sentinel   = "stale-parse-sentinel-model"
		failBody   = `{"error":{"type":"rate_limit_error","message":"fixture rejected attempt"}}`
		completion = "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_t69_accepted\",\"status\":\"completed\",\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}}\n\n"
	)

	for _, tc := range []struct{ name, firstMap, nextMap string }{
		{"same mapping", mappedA, mappedA},
		{"mapping to mapping", mappedA, mappedB},
		{"mapping to none", mappedA, ""},
		{"none to mapping", "", mappedB},
		{"none to none", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			newAccount := func(id int64, priority int, mapping string) service.Account {
				credentials := map[string]any{"api_key": "fixture-api-key", "base_url": "https://ac153-t69.example.invalid"}
				if mapping != "" {
					credentials["model_mapping"] = map[string]any{client: mapping}
				}
				return service.Account{
					ID: id, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Credentials: credentials,
				}
			}
			body := `{"model" : "gpt-5.4", "stream":true, "instructions":"fixture continuation", "input":[` +
				`{"type":"function_call", "call_id":"call_t69", "name":"local_lookup", "arguments":"{\"id\":9007199254740993}"},` +
				`{"type":"function_call_output", "call_id":"call_t69", "output":"保留原字节 \/ ` + strings.Repeat("y", 8<<10) + `"}],` +
				`"store":false, "fixture_number":1.2300e-4}`
			wantBody := func(mapping string) []byte {
				if mapping == "" {
					return []byte(body)
				}
				return []byte(strings.Replace(body, `"gpt-5.4"`, `"`+mapping+`"`, 1))
			}

			// Stale graph: the same document as the caller's body, but with a model
			// that no attempt should ever send.
			decoder := json.NewDecoder(strings.NewReader(body))
			decoder.UseNumber()
			var stale map[string]any
			require.NoError(t, decoder.Decode(&stale))
			stale["model"] = sentinel

			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				firstID:  {{status: http.StatusTooManyRequests, body: failBody}},
				secondID: {{body: completion}},
			})
			h := newOpenAINoAccountTestHandler(t, []service.Account{
				newAccount(firstID, 0, tc.firstMap), newAccount(secondID, 1, tc.nextMap),
			}, upstream)
			c, rec := newOpenAINoAccountTestContext("/openai/v1/responses", body)
			c.Set(service.OpenAIParsedRequestBodyKey, stale)

			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "resp_t69_accepted")
			require.NotContains(t, rec.Body.String(), "fixture rejected attempt")
			require.Len(t, upstream.requests, 2)
			for i, want := range []struct {
				accountID int64
				mapping   string
			}{{firstID, tc.firstMap}, {secondID, tc.nextMap}} {
				request := upstream.requests[i]
				require.Equal(t, want.accountID, request.accountID)
				require.Equal(t, "/v1/responses", request.path)
				require.NotContains(t, string(request.body), sentinel, "attempt %d sent the stale parsed model", i+1)
				require.True(t, bytes.Equal(wantBody(want.mapping), request.body),
					"attempt %d wire body differs from the original other than its account mapping", i+1)
			}
		})
	}
}
