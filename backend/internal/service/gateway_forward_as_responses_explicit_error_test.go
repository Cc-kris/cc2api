package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestHandleResponsesStreamingResponse_AC149ExplicitErrorBoundaries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const payload = `{"error":{"type":"overloaded_error","message":"fixture upstream overloaded"}}`
	const upstreamError = "event:error\ndata:" + payload + "\n\n"
	const stopReason = "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"}}\n\n"
	for _, tc := range []struct {
		name         string
		beforeError  string
		flushHeaders bool
		continuation bool
	}{
		{name: "before_commit"},
		{name: "after_header_flush", flushHeaders: true},
		{name: "after_stop_reason_not_terminal", beforeError: responsesContinuationAnthropicEvents("msg_stopped", "partial", false) + "\n" + stopReason},
		{name: "after_written_terminal", beforeError: responsesContinuationAnthropicEvents("msg_stopped", "complete", true) + "\n"},
		{name: "opted_in_safe_continuation", beforeError: responsesContinuationAnthropicEvents("msg_continuing", "partial", false) + "\n", continuation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			if tc.flushHeaders {
				c.Writer.Flush()
				require.True(t, rec.Flushed)
				require.Empty(t, rec.Body.String())
			}
			if tc.continuation {
				AttachStreamContinuation(c)
			}
			result, err := (&GatewayService{}).handleResponsesStreamingResponse(
				&http.Response{Body: io.NopCloser(strings.NewReader(tc.beforeError + upstreamError))},
				c, "claude-sonnet-4-6", "claude-sonnet-4-6", nil, time.Now(), apicompat.ResponsesClientToolMapping{},
			)
			require.Nil(t, result)
			out := rec.Body.String()
			switch tc.name {
			case "before_commit":
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, http.StatusBadGateway, failover.StatusCode)
				require.JSONEq(t, payload, string(failover.ResponseBody))
				require.False(t, failover.SafeToFailoverAfterWrite)
				require.False(t, c.Writer.Written())
				require.Empty(t, out)
			case "opted_in_safe_continuation":
				var failover *UpstreamFailoverError
				require.ErrorAs(t, err, &failover)
				require.Equal(t, GatewayFailureReasonStreamInterrupted, failover.Reason)
				require.True(t, failover.SafeToFailoverAfterWrite)
				require.NotNil(t, failover.ObservedUsage)
				require.Equal(t, 10, failover.ObservedUsage.InputTokens)
				require.Contains(t, out, `"delta":"partial"`)
				require.NotContains(t, out, "response.failed")
				require.NotContains(t, out, "response.completed")
			case "after_written_terminal":
				var eventError *sseStreamErrorEventError
				require.ErrorAs(t, err, &eventError)
				require.True(t, IsResponseCommitted(c))
				require.Equal(t, 1, strings.Count(out, "event: response.completed\n"))
				require.NotContains(t, out, "response.failed")
			default:
				var eventError *sseStreamErrorEventError
				require.ErrorAs(t, err, &eventError)
				require.True(t, IsResponseCommitted(c))
				require.Equal(t, 1, strings.Count(out, "event: response.failed\n"))
				require.NotContains(t, out, "response.completed")
				wire := responsesContinuationSSEData(out)
				require.NotEmpty(t, wire)
				require.Equal(t, "fixture upstream overloaded", gjson.Get(wire[len(wire)-1], "response.error.message").String())
			}
		})
	}
}
