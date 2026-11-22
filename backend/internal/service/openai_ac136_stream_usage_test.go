package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIAC136StreamProgressiveUsageAuthority(t *testing.T) {
	const progressive = `data: {"type":"response.in_progress","response":{"id":"resp_usage","usage":{"input_tokens":17,"output_tokens":1,"input_tokens_details":{"cached_tokens":4}}}}` + "\n\n" +
		`data: {"type":"response.output_text.delta","delta":"visible","usage":{"input_tokens":0,"output_tokens":5,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":3}}}` + "\n\n"

	for _, tc := range []struct {
		name     string
		terminal string
		want     OpenAIUsage
	}{
		{
			name:     "terminal without usage retains progressive fields",
			terminal: `{"type":"response.completed","response":{"id":"resp_usage","status":"completed"}}`,
			want:     OpenAIUsage{InputTokens: 17, OutputTokens: 5, CacheReadInputTokens: 4, CacheCreationInputTokens: 3},
		},
		{
			name:     "terminal usage replaces all progressive fields",
			terminal: `{"type":"response.completed","response":{"id":"resp_usage","status":"completed","usage":{"input_tokens":19,"output_tokens":7,"input_tokens_details":{"cached_tokens":0}}}}`,
			want:     OpenAIUsage{InputTokens: 19, OutputTokens: 7},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			svc := &OpenAIGatewayService{cfg: &config.Config{}}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(progressive + "data: " + tc.terminal + "\n\n")),
			}
			t.Cleanup(func() { _ = resp.Body.Close() })
			result, err := svc.handleStreamingResponse(c.Request.Context(), resp, c, &Account{ID: 1, Platform: PlatformOpenAI}, time.Now(), "fixture-model", "fixture-model")
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, result.usage)
			require.Equal(t, tc.want, *result.usage)
			require.Contains(t, rec.Body.String(), `"delta":"visible"`)
			require.Equal(t, 1, strings.Count(rec.Body.String(), `"type":"response.completed"`))
		})
	}
}
