package handler

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// An Anthropic message_delta carrying only usage emits no Responses business
// event. Both clean EOF and a read error must end the stream explicitly, with
// the observed usage attributed once to the account that sent it.
func TestGatewayHandlerResponses_T65UsageThenEOFWritesOneFailureAndBillsOnce(t *testing.T) {
	for _, tc := range []struct {
		name    string
		readErr error
		code    string
	}{
		{name: "clean EOF", code: "stream_incomplete"},
		{name: "unexpected EOF", readErr: io.ErrUnexpectedEOF, code: "stream_read_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newAC149UsageHarness(t, false, map[int64]ac149UsageScript{
				ac149FirstAccountID:    {body: ac149MessageDeltaUsageOnly, readErr: tc.readErr},
				ac149FallbackAccountID: {body: ac149FallbackSSE},
			})
			t.Cleanup(h.cleanup)

			synctest.Test(t, func(t *testing.T) {
				rec := serveAC149Usage(t, h, "/v1/responses", `{"model":"claude-sonnet-4-6","stream":true,"input":"hello"}`, "fixture-t65-usage-eof", (*GatewayHandler).Responses)
				wire := rec.Body.String()
				require.Equal(t, http.StatusOK, rec.Code, wire)
				require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
				frame, complete := strings.CutSuffix(wire, "\n\n")
				require.True(t, complete, "missing SSE terminator: %q", wire)
				payload, ok := strings.CutPrefix(frame, "event: response.failed\ndata: ")
				require.True(t, ok && !strings.ContainsAny(payload, "\r\n"), "expected one complete failure frame: %q", wire)
				require.True(t, gjson.Valid(payload), wire)
				require.Equal(t, "response.failed", gjson.Get(payload, "type").String())
				require.Equal(t, tc.code, gjson.Get(payload, "response.error.code").String())
				require.NotEmpty(t, gjson.Get(payload, "response.id").String())
				require.Equal(t, gjson.Number, gjson.Get(payload, "sequence_number").Type)

				require.Equal(t, 1, h.upstream.callCount(ac149FirstAccountID))
				require.Zero(t, h.upstream.callCount(ac149FallbackAccountID))
				applied, calls := h.billing.snapshot()
				require.Equal(t, 1, calls)
				require.Len(t, applied, 1)
				require.EqualValues(t, ac149FirstAccountID, applied[0].AccountID)
				require.Equal(t, 11, applied[0].InputTokens)
				require.Equal(t, 7, applied[0].OutputTokens)

				logs := h.usage.snapshot()
				require.Len(t, logs, 1)
				require.EqualValues(t, ac149FirstAccountID, logs[0].AccountID)
				require.Equal(t, 11, logs[0].InputTokens)
				require.Equal(t, 7, logs[0].OutputTokens)
				require.Equal(t, applied[0].RequestID, logs[0].RequestID)
			})
		})
	}
}
