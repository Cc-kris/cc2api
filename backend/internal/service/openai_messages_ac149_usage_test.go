package service

import (
	"encoding/json"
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

func TestOpenAIMessagesAC149_ConflictingTerminalUsagePrefersNested(t *testing.T) {
	const (
		created = `data: {"type":"response.created","response":{"id":"resp_fixture","status":"in_progress"}}` + "\n\n"
		nested  = `{"input_tokens":21,"output_tokens":9,"total_tokens":30,"input_tokens_details":{"cached_tokens":6}}`
	)
	wantResult := OpenAIUsage{InputTokens: 21, OutputTokens: 9, CacheReadInputTokens: 6}
	// Messages wire input_tokens excludes the cache read bucket; the result
	// supplied to accounting carries the upstream input total and cache bucket.
	wantWire := apicompat.AnthropicUsage{InputTokens: 15, OutputTokens: 9, CacheReadInputTokens: 6}

	for _, tc := range []struct{ name, topLevel string }{
		{"conflicting_positive_top_level", `{"input_tokens":72,"output_tokens":18,"total_tokens":90,"input_tokens_details":{"cached_tokens":11}}`},
		{"zero_top_level", `{"input_tokens":0,"output_tokens":0,"total_tokens":0,"input_tokens_details":{"cached_tokens":0}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			terminal := `data: {"type":"response.completed","usage":` + tc.topLevel + `,"response":{"id":"resp_fixture","status":"completed","usage":` + nested + `}}` + "\n\n"
			for _, mode := range []string{"buffered", "streaming"} {
				t.Run(mode, func(t *testing.T) {
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": {"text/event-stream"}},
						Body:       io.NopCloser(strings.NewReader(created + terminal)),
					}
					svc := &OpenAIGatewayService{}
					forward := svc.handleAnthropicBufferedStreamingResponse
					if mode == "streaming" {
						forward = svc.handleAnthropicStreamingResponse
					}
					result, err := forward(resp, c, "public-model", "billing-model", "upstream-model", time.Now())
					require.NoError(t, err)
					require.NotNil(t, result)
					require.Equal(t, "resp_fixture", result.ResponseID)
					require.Equal(t, mode == "streaming", result.Stream)
					require.Equal(t, wantResult, result.Usage)
					require.Equal(t, http.StatusOK, rec.Code)

					if mode == "buffered" {
						require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
						var message apicompat.AnthropicResponse
						require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &message))
						require.Equal(t, wantWire, message.Usage)
						return
					}

					require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
					var usages []apicompat.AnthropicUsage
					stops := 0
					for _, line := range strings.Split(rec.Body.String(), "\n") {
						payload, ok := strings.CutPrefix(line, "data: ")
						if !ok {
							continue
						}
						var event apicompat.AnthropicStreamEvent
						require.NoError(t, json.Unmarshal([]byte(payload), &event))
						if event.Type == "message_stop" {
							stops++
						}
						if event.Type == "message_delta" {
							require.NotNil(t, event.Usage)
							usages = append(usages, *event.Usage)
						}
					}
					require.Equal(t, []apicompat.AnthropicUsage{wantWire}, usages, "emit terminal usage once on the wire")
					require.Equal(t, 1, stops)
				})
			}
		})
	}
}
