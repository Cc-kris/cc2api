package service

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestGrokT27ResponsesReasoningBillingHTTPAndWS(t *testing.T) {
	for _, tc := range []struct {
		name                                string
		usage                               string
		input, originalOutput, billedOutput int
	}{
		{"independent", `"input_tokens":32,"output_tokens":9,"total_tokens":151,"output_tokens_details":{"reasoning_tokens":110}`, 32, 9, 119},
		{"included", `"input_tokens":32,"output_tokens":119,"total_tokens":151,"output_tokens_details":{"reasoning_tokens":110}`, 32, 119, 119},
		{"partial", `"input_tokens":32,"output_tokens":9,"total_tokens":46,"output_tokens_details":{"reasoning_tokens":110}`, 32, 9, 14},
		{"extra unrelated gap", `"input_tokens":32,"output_tokens":9,"total_tokens":100,"output_tokens_details":{"reasoning_tokens":5}`, 32, 9, 14},
		{"negative gap", `"input_tokens":32,"output_tokens":9,"total_tokens":40,"output_tokens_details":{"reasoning_tokens":110}`, 32, 9, 9},
		{"negative counter", `"input_tokens":-1,"output_tokens":9,"total_tokens":100,"output_tokens_details":{"reasoning_tokens":110}`, -1, 9, 9},
		{"missing total", `"input_tokens":32,"output_tokens":9,"output_tokens_details":{"reasoning_tokens":110}`, 32, 9, 9},
		{"aliases", `"prompt_tokens":32,"completion_tokens":9,"total_tokens":135,"completion_tokens_details":{"reasoning_tokens":94}`, 32, 9, 103},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usageJSON := fmt.Sprintf(`{%s,"input_tokens_details":{"cached_tokens":3}}`, tc.usage)
			payload := []byte(fmt.Sprintf(`{"type":"response.completed","response":{"usage":%s}}`, usageJSON))
			var httpUsage, wsUsage OpenAIUsage
			(&OpenAIGatewayService{}).parseSSEUsageBytes(payload, &httpUsage)
			parseOpenAIWSResponseUsageFromCompletedEvent(payload, &wsUsage)
			require.Equal(t, tc.input, httpUsage.InputTokens)
			require.Equal(t, tc.billedOutput, httpUsage.OutputTokens)
			require.Equal(t, 3, httpUsage.CacheReadInputTokens)
			require.Equal(t, httpUsage, wsUsage)
			nonStream, ok := extractOpenAIUsageFromJSONBytes([]byte(`{"usage":` + usageJSON + `}`))
			require.True(t, ok)
			require.Equal(t, httpUsage, nonStream)

			var typed apicompat.ResponsesUsage
			require.NoError(t, json.Unmarshal([]byte(usageJSON), &typed))
			require.Equal(t, httpUsage, copyOpenAIUsageFromResponsesUsage(&typed))
			require.Equal(t, tc.originalOutput, typed.OutputTokens, "billing must not change client-visible usage")
		})
	}
}

func TestGrokT27RawChatReasoningBillingPreservesClientUsage(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		visible, total, billed int
	}{
		{"independent", 9, 135, 103},
		{"included", 103, 135, 103},
		{"no proof", 9, 0, 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usageJSON := fmt.Sprintf(`{"prompt_tokens":32,"completion_tokens":%d,"total_tokens":%d,"prompt_tokens_details":{"cached_tokens":3,"image_tokens":4},"completion_tokens_details":{"reasoning_tokens":94}}`, tc.visible, tc.total)
			streamUsage := extractCCStreamUsage(`{"choices":[],"usage":` + usageJSON + `}`)
			require.NotNil(t, streamUsage)
			require.Equal(t, OpenAIUsage{InputTokens: 32, OutputTokens: tc.billed, CacheReadInputTokens: 3, ImageInputTokens: 4}, *streamUsage)

			payload := `{"id":"chatcmpl-fixture","choices":[{"index":0,"message":{"role":"assistant","content":"hello"},"finish_reason":"stop"}],"usage":` + usageJSON + `}`
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(payload))}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig()}
			const model = "grok-4.6"
			result, err := svc.bufferRawChatCompletions(c, resp, &Account{Platform: PlatformGrok}, model, model, model, nil, nil, time.Now())
			require.NoError(t, err)
			require.Equal(t, *streamUsage, result.Usage)
			require.Equal(t, payload, recorder.Body.String())
		})
	}
}
