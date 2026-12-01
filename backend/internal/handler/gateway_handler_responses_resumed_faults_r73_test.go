package handler

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ac149R73WriteSpy counts downstream writes, and the subset that start after the request
// context is canceled. It wraps the gin writer used by the handler, so every write the
// gateway makes to the client passes through it.
type ac149R73WriteSpy struct {
	gin.ResponseWriter
	ctx             context.Context
	writes          atomic.Int64
	writesAfterGone atomic.Int64
}

func (s *ac149R73WriteSpy) note() {
	s.writes.Add(1)
	if s.ctx.Err() != nil {
		s.writesAfterGone.Add(1)
	}
}

func (s *ac149R73WriteSpy) Write(p []byte) (int, error) {
	s.note()
	return s.ResponseWriter.Write(p)
}

func (s *ac149R73WriteSpy) WriteString(str string) (int, error) {
	s.note()
	return s.ResponseWriter.WriteString(str)
}

func (s *ac149R73WriteSpy) Flush() {
	s.note()
	s.ResponseWriter.Flush()
}

// serveAC149R73Responses is serveAC149Usage with a caller-owned request context and a
// write spy in front of the gin writer. The request is otherwise identical.
func serveAC149R73Responses(h *ac149UsageHarness, ctx context.Context, body, requestID string) (*httptest.ResponseRecorder, *ac149R73WriteSpy) {
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	spy := &ac149R73WriteSpy{ResponseWriter: c.Writer, ctx: ctx}
	c.Writer = spy
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	reqCtx := context.WithValue(ctx, ctxkey.Group, h.group)
	reqCtx = context.WithValue(reqCtx, ctxkey.RequestID, requestID)
	c.Request = req.WithContext(reqCtx)
	c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
	h.handler.Responses(c)
	return rec, spy
}

// ac149R73HeartbeatOnly is an upstream body with only a ping and SSE comments, and no
// event that the gateway counts as meaningful.
const ac149R73HeartbeatOnly = ": keep-alive\n\n" +
	"event: ping\ndata: {\"type\":\"ping\"}\n\n" +
	": keep-alive\n\n"

// TestGatewayHandlerResponses_R73ResumedReadErrorAfterToolOutputWritesOneFailed covers a
// read error (neither EOF nor idle) after tool output in a resumed attempt. The stream is
// non-recoverable, so no further continuation may start. The committed stream must end
// with exactly one response.failed that reuses msg_A and has contiguous sequence numbers.
func TestGatewayHandlerResponses_R73ResumedReadErrorAfterToolOutputWritesOneFailed(t *testing.T) {
	h := newAC149UsageHarnessSteps(t, true, map[int64][]ac149UsageScript{
		ac149FirstAccountID:    {{body: ac149R73ResumeAttemptOne}},
		ac149FallbackAccountID: {{body: ac149R73ResumeAttemptTwo, readErr: io.ErrUnexpectedEOF}},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec, _ := serveAC149R73Responses(h, context.Background(), `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-r73-resumed-read-error")

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.False(t, strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json"), "committed stream must stay SSE, got %q", rec.Header().Get("Content-Type"))
		require.Contains(t, wire, `"type":"function_call"`, "resumed attempt must reach non-recoverable tool output, wire: %q", wire)
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Equal(t, 1, h.upstream.callCount(ac149FallbackAccountID), "a read error after tool output must not start another continuation")

		require.Equal(t, 1, strings.Count(wire, "event: response.failed"), "exactly one response.failed, wire: %q", wire)
		require.NotContains(t, wire, "response.completed")
		require.NotContains(t, wire, "msg_fallback")

		frames := ac149R73DataFrames(wire)
		require.NotEmpty(t, frames, "wire: %q", wire)
		createdID := ""
		for _, f := range frames {
			if gjson.Get(f, "type").String() == "response.created" {
				createdID = gjson.Get(f, "response.id").String()
			}
		}
		require.Equal(t, "msg_A", createdID, "wire: %q", wire)

		last := frames[len(frames)-1]
		require.Equal(t, "response.failed", gjson.Get(last, "type").String(), "wire: %q", wire)
		require.Equal(t, "msg_A", gjson.Get(last, "response.id").String(), "failed event must reuse the client-visible id, wire: %q", wire)
		require.Equal(t, "stream_read_error", gjson.Get(last, "response.error.code").String(), "read error must not be reported as idle, wire: %q", wire)
		for i, f := range frames {
			require.True(t, gjson.Get(f, "sequence_number").Exists(), "frame %d lacks sequence_number: %q", i, f)
			if i > 0 {
				require.Equal(t, gjson.Get(frames[i-1], "sequence_number").Int()+1, gjson.Get(f, "sequence_number").Int(), "sequence gap at frame %d, wire: %q", i, wire)
			}
		}

		// Observed usage from the first attempt (message_start) plus the tool attempt's
		// message_start usage, recorded by the in-memory billing mock. Not SQL settlement.
		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Len(t, h.usage.snapshot(), 1)
	})
}

// TestGatewayHandlerResponses_R73ResumedHeartbeatOnlyThenEOFEndsWithOneFailed covers a
// resumed attempt that delivers only heartbeats (ping and SSE comments) before EOF. The
// attempt is recoverable because only text was committed, so the gateway may try the
// next account. With only two accounts, that attempt is exhausted. The client must still
// get one legal terminal with msg_A and no success event, and no replay from the fallback.
func TestGatewayHandlerResponses_R73ResumedHeartbeatOnlyThenEOFEndsWithOneFailed(t *testing.T) {
	h := newAC149UsageHarnessSteps(t, true, map[int64][]ac149UsageScript{
		ac149FirstAccountID:    {{body: ac149R73ResumeAttemptOne}},
		ac149FallbackAccountID: {{body: ac149R73HeartbeatOnly}},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec, _ := serveAC149R73Responses(h, context.Background(), `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-r73-heartbeat-eof")

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Equal(t, 1, h.upstream.callCount(ac149FallbackAccountID))

		require.NotContains(t, wire, "response.completed")
		require.NotContains(t, wire, "msg_fallback")
		require.Equal(t, 1, strings.Count(wire, "event: response.failed"), "exactly one response.failed, wire: %q", wire)

		frames := ac149R73DataFrames(wire)
		require.NotEmpty(t, frames, "wire: %q", wire)
		last := frames[len(frames)-1]
		require.Equal(t, "response.failed", gjson.Get(last, "type").String(), "wire: %q", wire)
		require.Equal(t, "msg_A", gjson.Get(last, "response.id").String(), "failed event must reuse the client-visible id, wire: %q", wire)
		for i := 1; i < len(frames); i++ {
			require.Equal(t, gjson.Get(frames[i-1], "sequence_number").Int()+1, gjson.Get(frames[i], "sequence_number").Int(), "sequence gap at frame %d, wire: %q", i, wire)
		}
		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls)
		require.Len(t, applied, 1)
		require.Equal(t, ac149FirstAccountID, applied[0].AccountID, "the heartbeat-only attempt must not replace observed usage")
		require.Equal(t, 11, applied[0].InputTokens)
		require.Equal(t, 1, applied[0].OutputTokens)
	})
}

// TestGatewayHandlerResponses_R73ClientDisconnectBeforeIdleWritesNothingAfterGone cancels
// the request context at the point where the upstream would stall. The gateway must not
// write any downstream frame after the cancellation, must not fail over, and must keep
// the observed usage from the fixture for billing.
func TestGatewayHandlerResponses_R73ClientDisconnectBeforeIdleWritesNothingAfterGone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := newAC149UsageHarnessSteps(t, true, map[int64][]ac149UsageScript{
		ac149FirstAccountID: {{
			body:       ac149R73ResumeAttemptOne,
			stallAfter: true,
			onStall:    cancel,
		}},
		ac149FallbackAccountID: {{body: ac149FallbackSSE}},
	})
	t.Cleanup(h.cleanup)

	synctest.Test(t, func(t *testing.T) {
		rec, spy := serveAC149R73Responses(h, ctx, `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-r73-disconnect-before-idle")

		wire := rec.Body.String()
		require.Equal(t, http.StatusOK, rec.Code)
		require.Positive(t, spy.writes.Load(), "writes before the disconnect must occur, otherwise the guard is untested")
		require.Zero(t, spy.writesAfterGone.Load(), "downstream writes after client disconnect, total writes %d", spy.writes.Load())
		require.Zero(t, strings.Count(wire, "response.failed"), "a disconnected client must not receive a terminal, wire: %q", wire)
		require.NotContains(t, wire, "response.completed")
		require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
		require.Zero(t, h.upstream.callCount(ac149FallbackAccountID), "disconnect must not start a failover")

		// Observed usage only: input 11 and output 1 from the fixture's message_start.
		applied, calls := h.billing.snapshot()
		require.Equal(t, 1, calls, "observed usage must be billed exactly once")
		require.Len(t, applied, 1)
		require.Equal(t, 11, applied[0].InputTokens)
		require.Equal(t, 1, applied[0].OutputTokens)
	})
}
