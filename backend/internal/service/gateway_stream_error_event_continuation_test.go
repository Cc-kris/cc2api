package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// T68/AC152: an Anthropic SSE event:error after committed text output must use the
// explicit stream continuation contract (stream_interrupted failover, result=nil),
// and must not be rewritten into an ordinary 403 failover.
func TestGatewayService_ForwardSSEErrorEventAfterOutputUsesContinuation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	AttachStreamContinuation(c)

	body := []byte(`{"model":"claude-sonnet-4-6","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}]}`)
	parsed, err := ParseGatewayRequest(body, PlatformAnthropic)
	require.NoError(t, err)

	upstreamSSE := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":1000,"cache_read_input_tokens":20}}}`,
		"",
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
		"",
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		"",
		`event: error`,
		`data: {"type":"error","error":{"type":"overloaded_error","message":"synthetic overload"}}`,
		"",
		"",
	}, "\n")
	upstream := &anthropicHTTPUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstreamSSE)),
	}}
	svc := newForwardPartialUsageServiceForTest(upstream)

	result, err := svc.Forward(context.Background(), c, newAnthropicOAuthAccountForPartialUsageTest(), parsed)
	require.Nil(t, result, "output already committed: continuation failover must keep result=nil")
	var foErr *UpstreamFailoverError
	require.True(t, errors.As(err, &foErr), "event:error after output must surface as UpstreamFailoverError, got %v", err)
	require.True(t, foErr.SafeToFailoverAfterWrite)
	require.Equal(t, GatewayFailureReasonStreamInterrupted, foErr.Reason)
	require.NotNil(t, foErr.ObservedUsage)
	require.Equal(t, 1000, foErr.ObservedUsage.InputTokens)
	require.Equal(t, 20, foErr.ObservedUsage.CacheReadInputTokens)
	require.Equal(t, "claude-sonnet-4-6", foErr.ObservedModel)
	require.NotContains(t, rec.Body.String(), "message_stop", "no terminal success may be written after an upstream error event")
}
