package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOpenAIResponses_AC136NativeCompactionTriggerWire(t *testing.T) {
	const (
		first  = `{"type":"compaction_trigger","trigger":"manual"}`
		second = `{"type":"compaction_trigger","trigger":"threshold"}`
		user   = `{"type":"message", "role":"user", "content":"保留 \/ text"}`
		call   = `{"type":"function_call", "call_id":"fc_fixture", "name":"lookup", "arguments":"{\"number\":9007199254740993,\"rate\":1.2300e-4}"}`
		result = `{"type":"function_call_output", "call_id":"fc_fixture", "output":"synthetic"}`
		prefix = `{"model" : "gpt-5.4", "stream":true, "input":`
	)
	for _, tc := range []struct {
		name, input, want string
	}{
		{"misplaced", `[` + first + `, ` + user + `]`, `[` + user + `,` + first + `]`},
		{"duplicate", `[` + first + `, ` + user + `, ` + call + `, ` + second + `, ` + result + `]`, `[` + user + `,` + call + `,` + result + `,` + first + `]`},
		{"already_final", `[` + user + `, ` + first + `]`, `[` + user + `, ` + first + `]`},
		{"ordinary", `[` + user + `]`, `[` + user + `]`},
		{"malformed", `[` + user + `, ` + first, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type observation struct{ method, path, beta, body string }
			seen := make(chan observation, 2)
			upstream := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					http.Error(w, "fixture read failed", http.StatusInternalServerError)
					return
				}
				select {
				case seen <- observation{r.Method, r.URL.Path, r.Header.Get("x-codex-beta-features"), string(body)}:
				default:
					t.Error("too many upstream dispatches")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_compact_trigger_fixture\",\"output\":[{\"type\":\"compaction\",\"encrypted_content\":\"opaque\"}],\"usage\":{\"input_tokens\":2,\"output_tokens\":1,\"total_tokens\":3}}}\n\n")
			}))
			router := newCompactionWireRouter(t, upstream, true)
			request := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(prefix+tc.input+`}`))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("session-id", "compact-trigger-fixture")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, request)
			if tc.want == "" {
				require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
				require.Empty(t, seen, "malformed JSON must not be salvaged and forwarded")
				return
			}
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Contains(t, rec.Body.String(), "resp_compact_trigger_fixture")
			require.Len(t, seen, 1)
			got := <-seen
			require.Equal(t, http.MethodPost, got.method)
			require.Equal(t, "/v1/responses", got.path)
			if tc.name == "ordinary" {
				require.Empty(t, got.beta)
			} else {
				require.Equal(t, "remote_compaction_v2", got.beta)
			}
			require.Equal(t, prefix+tc.want+`}`, got.body)
		})
	}
}
