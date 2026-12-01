package handler

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Test-only edge cases for Responses continuation exhaustion. They use the streaming
// billing harness, which runs the real GatewayHandler and GatewayService against an
// in-process upstream and in-memory billing and usage repositories.

const (
	r65FirstAccountID    int64 = 16501
	r65FallbackAccountID int64 = 16502
	r65GroupID           int64 = 7001
)

// r65TextAttempt is one upstream Anthropic stream that emits real text and no terminal.
// The caller chooses usage so that a case can have observed tokens or none.
func r65TextAttempt(messageID, text string, inputTokens, outputTokens int) string {
	return sseEvent("message_start", fmt.Sprintf(
		`{"type":"message_start","message":{"id":%q,"type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":%d,"output_tokens":%d}}}`,
		messageID, inputTokens, outputTokens)) +
		sseEvent("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		sseEvent("content_block_delta", fmt.Sprintf(
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":%q}}`, text))
}

// r65ServeResponses posts a streaming /v1/responses request through the real handler.
func r65ServeResponses(h *streamBillingHarness, requestID string) *httptest.ResponseRecorder {
	body := `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
	ctx = context.WithValue(ctx, ctxkey.RequestID, requestID)
	c.Request = req.WithContext(ctx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Responses(c)
	return rec
}

// r65RequireOneFailed checks the committed stream: exactly one response.failed as the last
// frame, every client-visible response.id equal to wantID, contiguous sequence numbers,
// and no success terminal.
func r65RequireOneFailed(t *testing.T, wire, wantID string) {
	t.Helper()
	require.Equal(t, 1, strings.Count(wire, "event: response.failed"), "exactly one response.failed, wire: %q", wire)
	require.NotContains(t, wire, "response.completed", "wire: %q", wire)

	// Parse every byte, rather than collecting data lines and silently ignoring
	// a bare JSON body inserted before or after an otherwise valid SSE frame.
	stream, terminated := strings.CutSuffix(wire, "\n\n")
	require.True(t, terminated, "stream must end at an SSE frame boundary: %q", wire)
	var frames []string
	for i, frame := range strings.Split(stream, "\n\n") {
		eventLine, dataLine, found := strings.Cut(frame, "\n")
		require.True(t, found, "frame %d lacks event/data lines: %q", i, frame)
		event, eventOK := strings.CutPrefix(eventLine, "event: ")
		data, dataOK := strings.CutPrefix(dataLine, "data: ")
		require.True(t, eventOK && dataOK && !strings.Contains(data, "\n"), "invalid frame %d: %q", i, frame)
		require.True(t, gjson.Valid(data), "invalid JSON in frame %d: %q", i, data)
		require.Equal(t, event, gjson.Get(data, "type").String(), "frame %d event/type mismatch", i)
		require.Equal(t, gjson.Number, gjson.Get(data, "sequence_number").Type, "frame %d sequence must be numeric", i)
		frames = append(frames, data)
	}
	require.NotEmpty(t, frames, "wire: %q", wire)
	last := frames[len(frames)-1]
	require.Equal(t, "response.failed", gjson.Get(last, "type").String(), "wire: %q", wire)
	for i, f := range frames {
		if id := gjson.Get(f, "response.id"); id.Exists() {
			require.Equal(t, wantID, id.String(), "frame %d response.id, wire: %q", i, wire)
		}
		require.True(t, gjson.Get(f, "sequence_number").Exists(), "frame %d lacks sequence_number: %q", i, f)
		if i > 0 {
			require.Equal(t, gjson.Get(frames[i-1], "sequence_number").Int()+1, gjson.Get(f, "sequence_number").Int(),
				"sequence gap at frame %d, wire: %q", i, wire)
		}
	}
	require.Equal(t, wantID, gjson.Get(last, "response.id").String(), "failed event must reuse the client-visible id, wire: %q", wire)
}

// TestGatewayHandlerResponses_R65TextOnlyBothAttemptsNoUsageExhaustsWithOneFailed covers
// case (1). Both attempts emit real client text and neither reports tokens. Each attempt
// ends in a recoverable read error, so the fallback is exhausted with no observed usage.
// The client must get one response.failed that reuses msg_A, and nothing is billed.
func TestGatewayHandlerResponses_R65TextOnlyBothAttemptsNoUsageExhaustsWithOneFailed(t *testing.T) {
	accounts := []*service.Account{
		newStreamBillingAccount(r65FirstAccountID, r65GroupID, 1),
		newStreamBillingAccount(r65FallbackAccountID, r65GroupID, 2),
	}
	h := newStreamBillingHarness(t, true, accounts, map[int64][]streamBillingUpstreamStep{
		r65FirstAccountID:    {{body: r65TextAttempt("msg_A", "ALPHA ", 0, 0), readErr: io.ErrUnexpectedEOF}},
		r65FallbackAccountID: {{body: r65TextAttempt("msg_B", "BETA ", 0, 0), readErr: io.ErrUnexpectedEOF}},
	})
	t.Cleanup(h.cleanup)

	rec := r65ServeResponses(h, "fixture-r65-text-only-exhaust")
	wire := rec.Body.String()
	t.Logf("case1 wire: %q", wire)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, 1, h.upstream.callCount(r65FirstAccountID))
	require.Equal(t, 1, h.upstream.callCount(r65FallbackAccountID))
	require.Contains(t, wire, "ALPHA ")
	require.Contains(t, wire, "BETA ")
	r65RequireOneFailed(t, wire, "msg_A")

	applied, calls := h.billing.snapshot()
	require.Zero(t, calls, "no observed tokens means no settlement, applied: %d", len(applied))
	require.Empty(t, h.usage.snapshot())
}

// TestGatewayHandlerResponses_R65ResumedHTTPRejectAfterInterruptEndsWithOneFailed covers
// case (2). The first account emits observed text and usage, then a recoverable read error
// interrupts it. The only remaining account rejects the continuation with an HTTP status
// before any resumed event. The open logical stream must still end with one response.failed
// that reuses msg_A, and only the observed first attempt is settled (11 input, 1 output).
func TestGatewayHandlerResponses_R65ResumedHTTPRejectAfterInterruptEndsWithOneFailed(t *testing.T) {
	cases := []struct {
		name   string
		status int
	}{
		{name: "status500", status: http.StatusInternalServerError},
		{name: "status400", status: http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			accounts := []*service.Account{
				newStreamBillingAccount(r65FirstAccountID, r65GroupID, 1),
				newStreamBillingAccount(r65FallbackAccountID, r65GroupID, 2),
			}
			h := newStreamBillingHarness(t, true, accounts, map[int64][]streamBillingUpstreamStep{
				r65FirstAccountID: {{body: r65TextAttempt("msg_A", "ALPHA ", 11, 1), readErr: io.ErrUnexpectedEOF}},
				r65FallbackAccountID: {{
					status: tc.status,
					body:   `{"type":"error","error":{"type":"api_error","message":"synthetic reject"}}`,
				}},
			})
			t.Cleanup(h.cleanup)

			rec := r65ServeResponses(h, "fixture-r65-resumed-reject-"+tc.name)
			wire := rec.Body.String()
			t.Logf("case2 %s wire: %q", tc.name, wire)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, 1, h.upstream.callCount(r65FirstAccountID))
			require.Positive(t, h.upstream.callCount(r65FallbackAccountID))
			require.Contains(t, wire, "ALPHA ")
			require.NotContains(t, wire, "synthetic reject")
			r65RequireOneFailed(t, wire, "msg_A")

			applied, calls := h.billing.snapshot()
			require.Equal(t, 1, calls, "only the observed first attempt is settled")
			require.Len(t, applied, 1)
			require.Equal(t, r65FirstAccountID, applied[0].AccountID)
			require.Equal(t, 11, applied[0].InputTokens)
			require.Equal(t, 1, applied[0].OutputTokens)
		})
	}
}
