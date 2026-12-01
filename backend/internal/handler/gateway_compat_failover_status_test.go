package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnthropicCompatFailoverExhaustedMatchesNativeHTTPStatus(t *testing.T) {
	h := &GatewayHandler{}
	for _, status := range []int{400, 401, 403, 410, 429, 500, 502, 503, 504, 529} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			lastErr := &service.UpstreamFailoverError{StatusCode: status, ResponseBody: []byte(`{"error":{"message":"Service moved"}}`)}
			native := httptest.NewRecorder()
			nc, _ := gin.CreateTestContext(native)
			nc.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			h.handleFailoverExhausted(nc, lastErr, service.PlatformAnthropic, false)
			responses := httptest.NewRecorder()
			rc, _ := gin.CreateTestContext(responses)
			rc.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			h.handleResponsesFailoverExhausted(rc, lastErr, false)
			chat := httptest.NewRecorder()
			cc, _ := gin.CreateTestContext(chat)
			cc.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			h.handleCCFailoverExhausted(cc, lastErr, false)
			require.Equal(t, native.Code, responses.Code)
			require.Equal(t, native.Code, chat.Code)
		})
	}
}

func TestGatewayHandlerResponses_R73ExhaustionWritesFailureOnlyForOnlineContinuation(t *testing.T) {
	h := &GatewayHandler{}
	for _, tc := range []struct {
		name   string
		err    *service.UpstreamFailoverError
		cancel bool
		want   bool
	}{
		{name: "interrupted", err: (&service.StreamContinuation{}).NewStreamInterruptedFailover("fixture"), want: true},
		{name: "unsupported", err: service.NewStreamContinuationUnsupportedFailover(), want: true},
		{name: "ordinary", err: &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway}},
		{name: "other safe error", err: &service.UpstreamFailoverError{StatusCode: http.StatusBadGateway, SafeToFailoverAfterWrite: true}},
		{name: "canceled", err: service.NewStreamContinuationUnsupportedFailover(), cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(ctx)
			sc := service.AttachStreamContinuation(c)
			sc.RewriteResponsesData(`{"type":"response.created","response":{"id":"resp_fixture"},"sequence_number":0}`, false)
			const delta = `{"type":"response.output_text.delta","delta":"fixture","sequence_number":1}`
			sc.RewriteResponsesData(delta, true)
			c.Header("Content-Type", "text/event-stream")
			_, err := c.Writer.WriteString("event: response.output_text.delta\ndata: " + delta + "\n\n")
			require.NoError(t, err)
			c.Writer.Flush()
			before := rec.Body.Len()
			if tc.cancel {
				cancel()
			}

			h.handleResponsesFailoverExhausted(c, tc.err, true)

			require.Equal(t, http.StatusOK, rec.Code)
			tail := rec.Body.String()[before:]
			if tc.want {
				require.Contains(t, tail, "event: response.failed\n")
				frames := ac149R73DataFrames(tail)
				require.Len(t, frames, 1)
				require.JSONEq(t, `{"type":"response.failed","sequence_number":2,"response":{"id":"resp_fixture","object":"response","status":"failed","output":[],"error":{"code":"server_error","message":"All available accounts exhausted"}}}`, frames[0])
				return
			}
			require.Empty(t, tail)
		})
	}
}
