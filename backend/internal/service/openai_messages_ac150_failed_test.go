package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMessagesAdapterAC150KeepaliveCommitsBeforeFailure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	synctest.Test(t, func(t *testing.T) {
		const failed = `{"type":"response.failed","response":{"id":"resp_fixture","status":"failed","error":{"code":"server_error","message":"Synthetic upstream failure"}}}`
		upstream, feed := io.Pipe()
		defer upstream.Close()
		go func() {
			defer feed.Close()
			time.Sleep(1500 * time.Millisecond)
			_, _ = io.WriteString(feed, "data: "+failed+"\n\n")
		}()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", nil)
		cfg := &config.Config{}
		cfg.Gateway.StreamKeepaliveInterval = 1
		svc := &OpenAIGatewayService{cfg: cfg}
		resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: upstream}
		_, err := svc.handleAnthropicStreamingResponse(resp, c, "gpt-5.4", "gpt-5.4", "gpt-5.4", time.Now(), &Account{ID: 15032, Platform: PlatformOpenAI})
		var failure *UpstreamFailoverError
		require.ErrorAs(t, err, &failure)
		require.False(t, failure.SafeToFailoverAfterWrite)
		require.Equal(t, failed, string(failure.RawFailedEvent))
		require.True(t, c.Writer.Written())
		require.True(t, rec.Flushed)
		require.Equal(t, "event: ping\ndata: {\"type\":\"ping\"}\n\n", rec.Body.String())
	})
}

// TestMessagesAdapterOrdinaryFailureTypedError verifies T66 / AC150 on the
// Anthropic Messages compatibility path: an ordinary response.failed terminal
// must never become a 200 OK Anthropic success, pre-output failures must return
// (nil, *UpstreamFailoverError) with nothing written to the client, and
// post-output failures must return (result, *UpstreamFailoverError) without
// emitting message_delta(end_turn) or message_stop.
func TestMessagesAdapterOrdinaryFailureTypedError(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const model = "gpt-5.4"
	const requestID = "rid_messages_ac150_fixture"
	const message = "Upstream could not finish the Messages response."
	const text = "Visible partial Messages text."
	const created = `data: {"type":"response.created","response":{"id":"resp_msg_fixture","model":"` + model + `","status":"in_progress"}}` + "\n\n"
	const delta = `data: {"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"` + text + `"}` + "\n\n"

	for _, tc := range []struct {
		name       string
		code       string
		wantStatus int
		stream     bool
		afterText  bool
	}{
		{name: "buffered server_error is 502", code: "server_error", wantStatus: http.StatusBadGateway},
		{name: "buffered rate_limit_exceeded is 429", code: "rate_limit_exceeded", wantStatus: http.StatusTooManyRequests},
		{name: "stream before output rate_limit_exceeded is 429", code: "rate_limit_exceeded", wantStatus: http.StatusTooManyRequests, stream: true},
		{name: "stream after text delta server_error is 502", code: "server_error", wantStatus: http.StatusBadGateway, stream: true, afterText: true},
		{name: "stream after text delta rate_limit_exceeded is 429", code: "rate_limit_exceeded", wantStatus: http.StatusTooManyRequests, stream: true, afterText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failed := `{"type":"response.failed","response":{"id":"resp_msg_fixture","object":"response","model":"` + model + `","status":"failed","output":[],"error":{"code":"` + tc.code + `","message":"` + message + `"},"usage":{"input_tokens":11,"output_tokens":3,"total_tokens":14}}}`
			sse := created
			if tc.afterText {
				sse += delta
			}
			sse += "event: response.failed\ndata: " + failed + "\n\n"
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {requestID}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}
			defer resp.Body.Close()

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			svc := &OpenAIGatewayService{}
			account := &Account{ID: 15031, Platform: PlatformOpenAI}

			var result *OpenAIForwardResult
			var err error
			start := time.Now()
			if tc.stream {
				result, err = svc.handleAnthropicStreamingResponse(resp, c, model, model, model, start, account)
			} else {
				result, err = svc.handleAnthropicBufferedStreamingResponse(resp, c, model, model, model, start, account)
			}

			var failure *UpstreamFailoverError
			require.ErrorAs(t, err, &failure)
			require.NotNil(t, failure)
			assert.Equal(t, tc.wantStatus, failure.StatusCode)
			assert.Equal(t, failed, string(failure.RawFailedEvent))
			assert.Equal(t, message, gjson.GetBytes(failure.ResponseBody, "error.message").String())

			wire := rec.Body.String()
			assert.NotContains(t, wire, "response.failed")
			assert.NotContains(t, wire, message)
			assert.NotContains(t, wire, "event: message_stop")
			assert.NotContains(t, wire, `"stop_reason":"end_turn"`)

			if tc.afterText {
				assert.True(t, c.Writer.Written())
				assert.True(t, rec.Flushed)
				assert.Contains(t, wire, "event: message_start\n")
				assert.Equal(t, 1, strings.Count(wire, `"text":"`+text+`"`))
				if assert.NotNil(t, result) {
					assert.Equal(t, requestID, result.RequestID)
					assert.True(t, result.Stream)
					assert.Equal(t, 11, result.Usage.InputTokens)
					assert.Equal(t, 3, result.Usage.OutputTokens)
				}
			} else {
				assert.Nil(t, result)
				assert.False(t, c.Writer.Written())
				assert.Empty(t, wire)
			}
		})
	}
}
