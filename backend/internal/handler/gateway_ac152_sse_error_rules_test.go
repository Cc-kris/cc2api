package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	middleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGatewayMessages_AC152SSEErrorReachesRulesAndOps(t *testing.T) {
	const (
		accountID = 7671
		message   = "Synthetic upstream overload"
		marker    = "fixture_extension_marker"
		data      = `{"type":"error","error":{"type":"overloaded_error","message":"` + message + `"},"` + marker + `":true}`
		body      = `{"model":"claude-sonnet-4-6","max_tokens":32,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
	)
	for _, tc := range []struct {
		name string
		rule bool
	}{
		{name: "default message and Ops"},
		{name: "rule matches original event data", rule: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newStreamBillingAccount(accountID, 0, 0)
			h := newStreamBillingHarness(t, false, []*service.Account{account}, map[int64][]streamBillingUpstreamStep{
				accountID: {{body: "event: error\ndata: " + data + "\n\n"}},
			})
			t.Cleanup(h.cleanup)
			if tc.rule {
				status, customMessage := http.StatusServiceUnavailable, "Synthetic local rule"
				h.handler.errorPassthroughService = service.NewErrorPassthroughService(ac150ChatRuleRepository{rule: &model.ErrorPassthroughRule{
					ID: 1, Name: "match SSE event extension", Enabled: true, Platforms: []string{service.PlatformAnthropic},
					ErrorCodes: []int{529}, Keywords: []string{marker}, MatchMode: model.MatchModeAll,
					ResponseCode: &status, CustomMessage: &customMessage,
				}}, nil)
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/messages", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			c.Request = req.WithContext(context.WithValue(req.Context(), ctxkey.Group, h.group))
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})
			h.handler.Messages(c)

			require.Len(t, h.upstream.requests, 1)
			require.True(t, gjson.ValidBytes(rec.Body.Bytes()), rec.Body.String())
			require.NotContains(t, rec.Body.String(), marker)
			require.NotContains(t, rec.Body.String(), message)
			require.Empty(t, h.usage.snapshot())
			_, calls := h.billing.snapshot()
			require.Zero(t, calls)
			if tc.rule {
				require.Equal(t, http.StatusServiceUnavailable, rec.Code)
				require.Equal(t, "Synthetic local rule", gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
				return
			}
			status, typ, sanitized := h.handler.mapUpstreamError(529)
			require.Equal(t, status, rec.Code)
			require.Equal(t, typ, gjson.GetBytes(rec.Body.Bytes(), "error.type").String())
			require.Equal(t, sanitized, gjson.GetBytes(rec.Body.Bytes(), "error.message").String())
			opsStatus, exists := c.Get(service.OpsUpstreamStatusCodeKey)
			require.True(t, exists)
			require.Equal(t, 529, opsStatus)
			require.Equal(t, message, c.GetString(service.OpsUpstreamErrorMessageKey))
		})
	}
}
