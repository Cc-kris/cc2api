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

func TestGrokXHighResponsesModelCapability(t *testing.T) {
	for _, tc := range []struct {
		model     string
		supported bool
	}{
		{"grok-4.6", true}, {"  X-AI/GROK-4.6-LATEST  ", true}, {"grok/grok-4.6", true},
		{"grok-4.5", false}, {"grok", false}, {"xai/grok-latest", false}, {"grok-build-0.1", false},
		{"grok-4.6-build", false}, {"grok-4.6-1101", false}, {"custom/grok-4.6", false},
	} {
		t.Run(tc.model, func(t *testing.T) {
			require.Equal(t, tc.supported, GrokSupportsXHighReasoningEffort(tc.model))
			for _, input := range []string{"xhigh", "extra-high", "max", "ultra", "medium"} {
				payload := []byte(`{"model":"incoming","reasoning":{"effort":"` + input + `","summary":"auto"},"reasoning_effort":"` + input + `","reasoningEffort":"` + input + `"}`)
				body, err := patchGrokResponsesBody(payload, tc.model)
				require.NoError(t, err)
				want := "high"
				if input == "medium" {
					want = input
				} else if tc.supported && (input == "xhigh" || input == "extra-high") {
					want = "xhigh"
				}
				require.Equal(t, tc.model, gjson.GetBytes(body, "model").String())
				for _, path := range []string{"reasoning.effort", "reasoning_effort", "reasoningEffort"} {
					require.Equal(t, want, gjson.GetBytes(body, path).String(), "%s (%s)", path, input)
				}
				require.Equal(t, "auto", gjson.GetBytes(body, "reasoning.summary").String())
			}
		})
	}
}

func TestGrokXHighAcrossResponsesAndRawChatAfterMapping(t *testing.T) {
	for _, protocol := range []string{"responses", "chat"} {
		for _, tc := range []struct{ model, effort, want string }{
			{"grok-4.6", "extra_high", "xhigh"}, {"grok-4.6-latest", "xhigh", "xhigh"},
			{"grok-4.5", "xhigh", "high"}, {"grok-4.6", "max", "high"},
		} {
			t.Run(protocol+"/"+tc.model+"/"+tc.effort, func(t *testing.T) {
				path := "/v1/responses"
				field := "reasoning.effort"
				body := `{"model":"friendly","input":"hello","reasoning":{"effort":"` + tc.effort + `"}}`
				reply := `{"id":"resp_fixture","object":"response","model":"` + tc.model + `","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":1}}`
				if protocol == "chat" {
					path, field = grokChatRawEndpoint, "reasoning_effort"
					body = `{"model":"friendly","messages":[{"role":"user","content":"hello"}],"reasoning_effort":"` + tc.effort + `"}`
					reply = `{"model":"` + tc.model + `","choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`
				}
				upstream := &httpUpstreamRecorder{resp: grokCompactWireReply(http.StatusOK, reply)}
				_, c, svc, account := setupGrokCompactWire(t, upstream)
				account.Credentials["model_mapping"] = map[string]any{"friendly": tc.model}
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				var result *OpenAIForwardResult
				var err error
				if protocol == "chat" {
					result, err = svc.ForwardAsChatCompletions(c.Request.Context(), c, account, []byte(body), "", "")
				} else {
					result, err = svc.forwardGrokResponses(c.Request.Context(), c, account, []byte(body), "friendly", false, time.Now())
				}
				require.NoError(t, err)
				require.Len(t, upstream.requests, 1)
				require.Equal(t, path, upstream.lastReq.URL.Path)
				require.Equal(t, tc.want, gjson.GetBytes(upstream.lastBody, field).String())
				require.NotNil(t, result.ReasoningEffort)
				require.Equal(t, tc.want, *result.ReasoningEffort)
			})
		}
	}
}
