package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardAsChatCompletions_AC149TerminalUsageReachesBillingAndClient(t *testing.T) {
	const topUsage = `{"input_tokens":21,"output_tokens":9,"total_tokens":30,"input_tokens_details":{"cached_tokens":4}}`
	const nestedUsage = `{"input_tokens":13,"output_tokens":7,"total_tokens":20,"input_tokens_details":{"cached_tokens":5}}`
	const zeroUsage = `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`
	for _, tc := range []struct {
		name           string
		stream         string
		options        string
		top            string
		nested         string
		input, out, cr int
	}{
		{"stream_nested_without_options", "true", "", "", nestedUsage, 13, 7, 5},
		{"stream_top_only_with_usage", "true", `,"stream_options":{"include_usage":true}`, topUsage, "", 21, 9, 4},
		{"stream_top_only_without_options", "true", "", topUsage, "", 21, 9, 4},
		{"stream_conflict_opt_out", "true", `,"stream_options":{"include_usage":false}`, topUsage, nestedUsage, 13, 7, 5},
		{"buffered_top_only", "false", "", topUsage, "", 21, 9, 4},
		{"buffered_conflict", "false", "", topUsage, nestedUsage, 13, 7, 5},
		{"stream_nested_zero", "true", "", topUsage, zeroUsage, 0, 0, 0},
		{"buffered_nested_zero", "false", "", topUsage, zeroUsage, 0, 0, 0},
		{"stream_missing_usage", "true", `,"stream_options":{"include_usage":true}`, "", "", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"gpt-5.4","messages":[{"role":"user","content":"hello"}],"stream":` + tc.stream + tc.options + `}`)
			response := `"response":{"id":"resp_ac149","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","id":"msg_ac149","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok"}]}]`
			if tc.nested != "" {
				response += `,"usage":` + tc.nested
			}
			terminal := `data: {"type":"response.completed",` + response + `}`
			if tc.top != "" {
				terminal += `,"usage":` + tc.top
			}
			terminal += "}\n\n"
			upstreamBody := `data: {"type":"response.created","response":{"id":"resp_ac149","status":"in_progress"}}` + "\n\n" +
				`data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\n" + terminal
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(upstreamBody)),
			}}
			svc := &OpenAIGatewayService{httpUpstream: upstream}
			account := &Account{
				ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Concurrency: 1,
				Credentials: map[string]any{"access_token": "fixture-token", "chatgpt_account_id": "fixture-account"},
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
			c.Request.Header.Set("Content-Type", "application/json")
			result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "gpt-5.4")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, tc.input, result.Usage.InputTokens)
			require.Equal(t, tc.out, result.Usage.OutputTokens)
			require.Equal(t, tc.cr, result.Usage.CacheReadInputTokens)

			var usage gjson.Result
			if tc.stream == "true" {
				frames := 0
				for _, line := range strings.Split(rec.Body.String(), "\n") {
					if payload, ok := strings.CutPrefix(line, "data: "); ok {
						if v := gjson.Get(payload, "usage"); v.IsObject() {
							frames++
							usage = v
						}
					}
				}
				require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]\n"))
				if tc.top == "" && tc.nested == "" {
					require.Zero(t, frames)
					return
				}
				require.Equal(t, 1, frames)
			} else {
				usage = gjson.Get(rec.Body.String(), "usage")
				require.True(t, usage.IsObject())
			}
			require.EqualValues(t, tc.input, usage.Get("prompt_tokens").Int())
			require.EqualValues(t, tc.out, usage.Get("completion_tokens").Int())
			require.EqualValues(t, tc.input+tc.out, usage.Get("total_tokens").Int())
			require.EqualValues(t, tc.cr, usage.Get("prompt_tokens_details.cached_tokens").Int())
		})
	}
}
