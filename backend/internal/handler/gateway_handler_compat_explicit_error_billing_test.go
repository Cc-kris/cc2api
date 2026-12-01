package handler

import (
	"bytes"
	"context"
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

func TestGatewayHandlerCompat_AC149ExplicitErrorDoesNotReplayOrBill(t *testing.T) {
	const secret = "fixture-ac149-private-query-value"
	const safeMessage = "synthetic upstream overload at https://compat.invalid/messages?key=***"
	const upstreamMessage = "synthetic upstream overload at https://compat.invalid/messages?key=" + secret
	for _, tt := range []struct {
		name       string
		path       string
		body       string
		serve      func(*GatewayHandler, *gin.Context)
		delta      string
		completion string
	}{
		{"chat", "/v1/chat/completions", `{"model":"claude-sonnet-4-6","max_tokens":1024,"stream":true,"messages":[{"role":"user","content":"hello"}]}`, (*GatewayHandler).ChatCompletions, `"content":"partial"`, `"finish_reason":"stop"`},
		{"responses", "/v1/responses", `{"model":"claude-sonnet-4-6","max_output_tokens":1024,"stream":true,"input":"hello"}`, (*GatewayHandler).Responses, `"delta":"partial"`, "response.completed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			first := newStreamBillingAccount(721, 0, 1)
			fallback := newStreamBillingAccount(722, 0, 2)
			wire := responsesContinuationAttemptSSE("msg_ac149_explicit", "partial", false) +
				sseEvent("message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":300}}`) +
				sseEvent("error", `{"type":"error","error":{"type":"overloaded_error","message":"`+upstreamMessage+`"}}`)
			h := newStreamBillingHarness(t, false, []*service.Account{first, fallback}, map[int64][]streamBillingUpstreamStep{
				first.ID:    {{body: wire}},
				fallback.ID: {{body: responsesContinuationAttemptSSE("msg_fallback", "must not replay", true)}},
			})
			t.Cleanup(h.cleanup)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, tt.path, bytes.NewBufferString(tt.body))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
			ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac149-explicit-"+tt.name)
			c.Request = req.WithContext(ctx)
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
			tt.serve(h.handler, c)

			require.Equal(t, http.StatusOK, rec.Code)
			out := rec.Body.String()
			require.Contains(t, out, tt.delta)
			require.NotContains(t, out, secret, "stream failure exposed the fixture query value")
			var failures []string
			if tt.name == "chat" {
				for _, line := range strings.Split(out, "\n") {
					data, ok := strings.CutPrefix(line, "data: ")
					if ok && gjson.Get(data, "error").Exists() {
						failures = append(failures, data)
					}
				}
				require.Len(t, failures, 1, "the compatibility handler must not append another error")
				require.Equal(t, "overloaded_error", gjson.Get(failures[0], "error.type").String())
				require.Equal(t, safeMessage, gjson.Get(failures[0], "error.message").String())
			} else {
				var responseID, lastEventType string
				var previousSequence int64 = -1
				for _, line := range strings.Split(out, "\n") {
					data, ok := strings.CutPrefix(line, "data: ")
					if !ok {
						continue
					}
					require.True(t, gjson.Valid(data), "Responses data must be a JSON event")
					sequence := gjson.Get(data, "sequence_number")
					require.True(t, sequence.Exists())
					require.Equal(t, previousSequence+1, sequence.Int())
					previousSequence = sequence.Int()
					lastEventType = gjson.Get(data, "type").String()
					switch lastEventType {
					case "response.created":
						responseID = gjson.Get(data, "response.id").String()
					case "response.failed":
						failures = append(failures, data)
					case "error", "response.done", "response.incomplete", "response.cancelled", "response.canceled":
						t.Fatal("unexpected terminal event")
					}
				}
				require.Len(t, failures, 1, "exactly one protocol failure must reach the client")
				require.Equal(t, "response.failed", lastEventType)
				require.Equal(t, 1, strings.Count(out, "event: response.failed\n"))
				require.NotEmpty(t, responseID)
				require.Equal(t, responseID, gjson.Get(failures[0], "response.id").String())
				require.Equal(t, "failed", gjson.Get(failures[0], "response.status").String())
				require.Equal(t, "overloaded_error", gjson.Get(failures[0], "response.error.code").String())
				require.Equal(t, safeMessage, gjson.Get(failures[0], "response.error.message").String())
			}
			rawOps, ok := c.Get(service.OpsStreamErrorKey)
			require.True(t, ok, "the same committed failure must reach Ops context")
			ops, ok := rawOps.(service.OpsStreamError)
			require.True(t, ok)
			require.False(t, strings.Contains(ops.Message, secret), "Ops stream failure exposed the fixture query value")
			require.Equal(t, safeMessage, ops.Message)
			require.Equal(t, "overloaded_error", ops.Code)
			require.Equal(t, http.StatusBadGateway, ops.IntendedStatus)
			require.NotContains(t, out, tt.completion)
			require.NotContains(t, rec.Body.String(), "data: [DONE]")
			require.Equal(t, 1, h.upstream.callCount(first.ID))
			require.Zero(t, h.upstream.callCount(fallback.ID))
			// This harness has no usage worker pool, so the check is synchronous.
			_, calls := h.billing.snapshot()
			require.Zero(t, calls, "an explicit upstream error is not the billable EOF path")
			require.Empty(t, h.usage.snapshot())
		})
	}
}
