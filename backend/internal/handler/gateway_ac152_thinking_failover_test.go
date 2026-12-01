package handler

import (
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

func TestGatewayMessages_AC152ThinkingProtocolReevaluatedOnFailover(t *testing.T) {
	const (
		primaryID, backupID = 7611, 7612
		requestedModel      = "claude-opus-4-6"
		primaryModel        = "claude-sonnet-4-5-20250929"
		history             = `{"type":"thinking","thinking":"fixture \/ historical block"}`
		text                = `{"type":"text","text":"prior answer"}`
		body                = `{"model":"` + requestedModel + `","max_tokens":2048,"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[` + history + `,` + text + `]},{"role":"user","content":"continue"}]}`
		failure             = `{"type":"error","error":{"type":"invalid_request_error","message":"Invalid signature in thinking block"}}`
	)
	for _, tc := range []struct {
		name, backupModel string
		keepHistory       bool
	}{
		{name: "passback retains history", backupModel: "deepseek-v4-pro", keepHistory: true},
		{name: "strict filters history", backupModel: "claude-sonnet-4-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary := newStreamBillingAccount(primaryID, 0, 0)
			primary.Credentials["base_url"] = "https://primary-thinking.fixture.invalid"
			primary.Credentials["model_mapping"] = map[string]any{requestedModel: primaryModel}
			primary.Extra["anthropic_passthrough"] = true
			backup := newStreamBillingAccount(backupID, 0, 1)
			backup.Credentials["base_url"] = "https://backup-thinking.fixture.invalid"
			backup.Credentials["model_mapping"] = map[string]any{requestedModel: tc.backupModel}
			success := `{"id":"msg_ac152_backup","type":"message","role":"assistant","model":"` + tc.backupModel + `","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":5}}`
			h := newStreamBillingHarness(t, false, []*service.Account{primary, backup}, map[int64][]streamBillingUpstreamStep{
				primaryID: {{status: http.StatusBadRequest, body: failure}},
				backupID:  {{body: success}},
			})
			t.Cleanup(h.cleanup)
			pool := service.NewUsageRecordWorkerPoolWithOptions(service.UsageRecordWorkerPoolOptions{WorkerCount: 1, QueueSize: 2})
			t.Cleanup(pool.Stop)
			h.handler.usageRecordWorkerPool = pool

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, h.group))
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
			h.handler.Messages(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, "msg_ac152_backup", gjson.GetBytes(rec.Body.Bytes(), "id").String())
			require.NotContains(t, rec.Body.String(), "Invalid signature")
			require.Len(t, h.upstream.requests, 2)
			first, second := h.upstream.requests[0], h.upstream.requests[1]
			require.EqualValues(t, primaryID, first.accountID)
			require.Equal(t, "/v1/messages", first.path)
			require.Equal(t, strings.Replace(body, requestedModel, primaryModel, 1), string(first.body))
			require.EqualValues(t, backupID, second.accountID)
			require.Equal(t, "/v1/messages", second.path)
			require.Equal(t, tc.backupModel, gjson.GetBytes(second.body, "model").String())
			content := gjson.GetBytes(second.body, "messages.1.content")
			if tc.keepHistory {
				require.Equal(t, "["+history+","+text+"]", content.Raw)
			} else {
				require.JSONEq(t, "["+text+"]", content.Raw)
			}

			pool.Stop()
			require.EqualValues(t, 1, pool.Stats().SuccessfulTasks)
			usage := h.usage.snapshot()
			require.Len(t, usage, 1)
			require.EqualValues(t, backupID, usage[0].AccountID)
			require.Equal(t, 17, usage[0].InputTokens)
			require.Equal(t, 5, usage[0].OutputTokens)
			applied, calls := h.billing.snapshot()
			require.Equal(t, 1, calls)
			require.Len(t, applied, 1)
			require.EqualValues(t, backupID, applied[0].AccountID)
		})
	}
}
