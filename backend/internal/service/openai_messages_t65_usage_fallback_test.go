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

// T65/AC149 synthetic protocol fixtures. Input is an in-memory SSE body; no
// network, no credentials, no persistent billing state.

const t65Created = `data: {"type":"response.created","response":{"id":"resp_t65","status":"in_progress"}}` + "\n\n"

func t65Forward(t *testing.T, mode string, body string) (*OpenAIForwardResult, *httptest.ResponseRecorder) {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
	svc := &OpenAIGatewayService{}
	forward := svc.handleAnthropicBufferedStreamingResponse
	if mode == "streaming" {
		forward = svc.handleAnthropicStreamingResponse
	}
	result, err := forward(resp, c, "public-model", "billing-model", "upstream-model", time.Now())
	require.NoError(t, err)
	require.NotNil(t, result)
	return result, rec
}

// Explicit nested zero wins over populated top-level usage. The accounting usage
// and the wire usage must both be zero, matching the precedence in the streaming
// converter where response.usage overrides top-level usage.
func TestOpenAIMessagesT65_NestedZeroBeatsPopulatedTopLevel(t *testing.T) {
	terminal := `data: {"type":"response.completed","usage":{"input_tokens":72,"output_tokens":18,"total_tokens":90,"input_tokens_details":{"cached_tokens":11}},"response":{"id":"resp_t65","status":"completed","usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0,"input_tokens_details":{"cached_tokens":0}}}}` + "\n\n"
	wantWire := apicompat.AnthropicUsage{}

	t.Run("buffered", func(t *testing.T) {
		result, rec := t65Forward(t, "buffered", t65Created+terminal)
		require.Equal(t, OpenAIUsage{}, result.Usage)
		var message apicompat.AnthropicResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &message))
		require.Equal(t, wantWire, message.Usage)
	})

	t.Run("streaming", func(t *testing.T) {
		result, rec := t65Forward(t, "streaming", t65Created+terminal)
		require.Equal(t, OpenAIUsage{}, result.Usage)
		var usages []apicompat.AnthropicUsage
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			payload, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var event apicompat.AnthropicStreamEvent
			require.NoError(t, json.Unmarshal([]byte(payload), &event))
			if event.Type == "message_delta" && event.Usage != nil {
				usages = append(usages, *event.Usage)
			}
		}
		require.Equal(t, []apicompat.AnthropicUsage{wantWire}, usages)
	})
}

// Top-level-only usage: the terminal event carries usage at the top level and
// no response.usage. Per AC149 the top-level usage must propagate to accounting
// and to the Anthropic wire usage in both buffered and streaming modes.
func TestOpenAIMessagesT65_TopLevelOnlyTerminalUsagePropagates(t *testing.T) {
	terminal := `data: {"type":"response.completed","usage":{"input_tokens":72,"output_tokens":18,"total_tokens":90},"response":{"id":"resp_t65","status":"completed"}}` + "\n\n"
	wantResult := OpenAIUsage{InputTokens: 72, OutputTokens: 18}
	wantWire := apicompat.AnthropicUsage{InputTokens: 72, OutputTokens: 18}

	t.Run("buffered", func(t *testing.T) {
		result, rec := t65Forward(t, "buffered", t65Created+terminal)
		require.Equal(t, "resp_t65", result.ResponseID)
		require.Equal(t, wantResult, result.Usage)
		var message apicompat.AnthropicResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &message))
		require.Equal(t, wantWire, message.Usage)
	})

	t.Run("streaming", func(t *testing.T) {
		result, rec := t65Forward(t, "streaming", t65Created+terminal)
		require.Equal(t, "resp_t65", result.ResponseID)
		require.Equal(t, wantResult, result.Usage)
		var usages []apicompat.AnthropicUsage
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			payload, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var event apicompat.AnthropicStreamEvent
			require.NoError(t, json.Unmarshal([]byte(payload), &event))
			if event.Type == "message_delta" && event.Usage != nil {
				usages = append(usages, *event.Usage)
			}
		}
		require.Equal(t, []apicompat.AnthropicUsage{wantWire}, usages)
	})
}

// Duplicate terminal events: the first terminal event wins. The second is never
// read, so its usage must not reach accounting or the wire.
func TestOpenAIMessagesT65_DuplicateTerminalUsesFirstAndEmitsOnce(t *testing.T) {
	first := `data: {"type":"response.completed","response":{"id":"resp_t65","status":"completed","usage":{"input_tokens":21,"output_tokens":9,"total_tokens":30,"input_tokens_details":{"cached_tokens":6}}}}` + "\n\n"
	second := `data: {"type":"response.completed","response":{"id":"resp_t65","status":"completed","usage":{"input_tokens":500,"output_tokens":400,"total_tokens":900,"input_tokens_details":{"cached_tokens":100}}}}` + "\n\n"
	wantResult := OpenAIUsage{InputTokens: 21, OutputTokens: 9, CacheReadInputTokens: 6}
	wantWire := apicompat.AnthropicUsage{InputTokens: 15, OutputTokens: 9, CacheReadInputTokens: 6}

	t.Run("buffered", func(t *testing.T) {
		result, rec := t65Forward(t, "buffered", t65Created+first+second)
		require.Equal(t, wantResult, result.Usage)
		var message apicompat.AnthropicResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &message))
		require.Equal(t, wantWire, message.Usage)
	})

	t.Run("streaming", func(t *testing.T) {
		result, rec := t65Forward(t, "streaming", t65Created+first+second)
		require.Equal(t, wantResult, result.Usage)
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
			if event.Type == "message_delta" && event.Usage != nil {
				usages = append(usages, *event.Usage)
			}
		}
		require.Equal(t, []apicompat.AnthropicUsage{wantWire}, usages, "emit terminal usage once on the wire")
		require.Equal(t, 1, stops)
	})
}
