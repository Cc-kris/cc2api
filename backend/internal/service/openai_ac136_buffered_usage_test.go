package service

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestOpenAIAC136BufferedSSEUsageAuthority(t *testing.T) {
	gin.SetMode(gin.TestMode)
	frame := func(payload string) string { return "data: " + payload + "\n\n" }
	prefix := frame(`{"type":"response.in_progress","response":{"id":"resp_failed","usage":{"input_tokens":500,"output_tokens":600,"output_tokens_details":{"image_tokens":700}}}}`) +
		frame(`{"type":"response.failed","response":{"id":"resp_failed","status":"failed"}}`) +
		frame(`{"type":"response.in_progress","response":{"id":"resp_success","usage":{"input_tokens":17,"output_tokens":1,"input_tokens_details":{"cached_tokens":4}}}}`) +
		frame(`{"type":"response.output_text.delta","delta":"visible","usage":{"input_tokens":0,"output_tokens":5,"input_tokens_details":{"cache_write_tokens":3}}}`)
	trailer := frame(`{"type":"response.in_progress","response":{"id":"resp_success","usage":{"input_tokens":800,"output_tokens":900}}}`)
	for _, mode := range []string{"standard", "passthrough"} {
		for _, tc := range []struct {
			name     string
			terminal string
			want     OpenAIUsage
		}{
			{
				name:     "progressive fallback is scoped to successful response",
				terminal: `{"type":"response.completed","response":{"id":"resp_success","status":"completed"}}`,
				want:     OpenAIUsage{InputTokens: 17, OutputTokens: 5, CacheReadInputTokens: 4, CacheCreationInputTokens: 3},
			},
			{
				name:     "explicit terminal zero supersedes fallback",
				terminal: `{"type":"response.completed","response":{"id":"resp_success","status":"completed","usage":{"input_tokens":0,"output_tokens":0}}}`,
				want:     OpenAIUsage{},
			},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				svc := &OpenAIGatewayService{}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
				resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}}
				body := []byte(prefix + frame(tc.terminal) + trailer + frame("[DONE]"))
				var usage *OpenAIUsage
				if mode == "passthrough" {
					result, err := svc.handlePassthroughSSEToJSON(resp, c, body, "fixture-model", "fixture-model")
					require.NoError(t, err)
					usage = result.usage
				} else {
					result, err := svc.handleSSEToJSON(resp, c, body, "fixture-model", "fixture-model")
					require.NoError(t, err)
					usage = result.usage
				}
				require.Equal(t, http.StatusOK, rec.Code)
				require.True(t, gjson.ValidBytes(rec.Body.Bytes()))
				require.Equal(t, "resp_success", gjson.GetBytes(rec.Body.Bytes(), "id").String())
				require.Equal(t, "visible", gjson.GetBytes(rec.Body.Bytes(), "output.0.content.0.text").String())
				require.NotNil(t, usage)
				require.Equal(t, tc.want, *usage)
			})
		}
	}
}
