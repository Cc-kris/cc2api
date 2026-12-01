package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestOpenAIResponsesPassthrough_AC150NonJSON2xxFailsOverToBackup verifies that
// OpenAI OAuth and API Key passthrough accounts receiving a non-JSON, non-SSE
// 200 text/plain body switch cleanly to a backup account without leaking raw
// upstream text and record usage only for the successful backup.
func TestOpenAIResponsesPassthrough_AC150NonJSON2xxFailsOverToBackup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		primaryID   = int64(15091)
		secondaryID = int64(15092)
		rawSecret   = "<html>upstream-passthrough-raw-secret-page</html>"
		okResp      = `{"id":"resp_pt_recovered","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered"}]}],"usage":{"input_tokens":14,"output_tokens":6,"total_tokens":20}}`
	)

	for _, auth := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		t.Run(auth, func(t *testing.T) {
			credsPrimary := map[string]any{"api_key": "fixture-primary", "base_url": "https://ac150-pt.invalid"}
			credsBackup := map[string]any{"api_key": "fixture-backup", "base_url": "https://ac150-pt.invalid"}
			if auth == service.AccountTypeOAuth {
				credsPrimary = map[string]any{"access_token": "fixture-oauth-primary"}
				credsBackup = map[string]any{"access_token": "fixture-oauth-backup"}
			}
			primary := service.Account{
				ID: primaryID, Name: "primary-pt", Platform: service.PlatformOpenAI, Type: auth,
				Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
				Credentials: credsPrimary,
				Extra:       map[string]any{"openai_passthrough": true},
			}
			backup := primary
			backup.ID, backup.Name, backup.Priority, backup.Credentials = secondaryID, "backup-pt", 1, credsBackup

			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				primaryID:   {{status: http.StatusOK, body: rawSecret}},
				secondaryID: {{status: http.StatusOK, body: okResp}},
			})
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Gateway.MaxAccountSwitches = 1
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billingCache.Stop)
			usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{primary, backup}},
				usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
				nil, nil, nil, nil, nil, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
			group := &service.Group{ID: 15093, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
			user := &service.User{ID: 15094, Status: service.StatusActive, Concurrency: 1, Balance: 10}
			key := &service.APIKey{ID: 15095, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":false,"input":"hello"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			h.Responses(c)

			require.Len(t, upstream.requests, 2, "non-JSON 2xx on passthrough must fail over to backup")
			require.Equal(t, primaryID, upstream.requests[0].accountID)
			require.Equal(t, secondaryID, upstream.requests[1].accountID)
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "resp_pt_recovered", gjson.Get(rec.Body.String(), "id").String())
			require.NotContains(t, rec.Body.String(), rawSecret)
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, secondaryID, logs[0].AccountID)
			require.Equal(t, 14, logs[0].InputTokens)
			require.Equal(t, 6, logs[0].OutputTokens)
		})
	}
}

// TestGatewayHandlerMessages_AC150NonJSON2xxFailsOverToBackup verifies that
// Anthropic Messages non-streaming 2xx non-JSON responses fail over to a backup
// account on both standard and API Key passthrough modes with a single balance charge.
func TestGatewayHandlerMessages_AC150NonJSON2xxFailsOverToBackup(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		rawSecret = "<html>502 Bad Gateway from proxy</html>"
		okBody    = `{"id":"msg_recovered","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1000,"output_tokens":200}}`
	)

	for _, passthrough := range []bool{false, true} {
		name := "standard"
		if passthrough {
			name = "apikey_passthrough"
		}
		t.Run(name, func(t *testing.T) {
			first := newStreamBillingAccount(15096, 0, 1)
			backup := newStreamBillingAccount(15097, 0, 2)
			first.Extra = map[string]any{"anthropic_passthrough": passthrough}
			backup.Extra = map[string]any{"anthropic_passthrough": passthrough}

			h := newStreamBillingHarness(t, false, []*service.Account{first, backup}, map[int64][]streamBillingUpstreamStep{
				first.ID:  {{status: http.StatusOK, body: rawSecret}},
				backup.ID: {{status: http.StatusOK, body: okBody}},
			})
			t.Cleanup(h.cleanup)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewBufferString(`{"model":"claude-sonnet-4-6","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"hello"}]}`))
			req.Header.Set("Content-Type", "application/json")
			ctx := context.WithValue(req.Context(), ctxkey.Group, h.group)
			ctx = context.WithValue(ctx, ctxkey.RequestID, "fixture-ac150-anth-nonjson")
			c.Request = req.WithContext(ctx)
			c.Set(string(middleware.ContextKeyAPIKey), h.apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: h.apiKey.UserID, Concurrency: 10})

			h.handler.Messages(c)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "msg_recovered", gjson.Get(rec.Body.String(), "id").String())
			require.NotContains(t, rec.Body.String(), rawSecret)
			require.Equal(t, 1, h.upstream.callCount(first.ID))
			require.Equal(t, 1, h.upstream.callCount(backup.ID))
			_, applyCalls := h.billing.snapshot()
			require.Equal(t, 1, applyCalls)
			logs := h.usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, backup.ID, logs[0].AccountID)
			require.Equal(t, 1000, logs[0].InputTokens)
			require.Equal(t, 200, logs[0].OutputTokens)
		})
	}
}
