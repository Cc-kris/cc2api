//go:build integration

package repository

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// v06T36Upstream is an in-memory OpenAI-compatible upstream. It serves a valid
// Chat Completions JSON completion and records every request path it receives.
type v06T36Upstream struct {
	mu    sync.Mutex
	paths []string
}

func (u *v06T36Upstream) respond(req *http.Request) *http.Response {
	u.mu.Lock()
	u.paths = append(u.paths, req.URL.Path)
	u.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-t36-ok"}},
		Body: io.NopCloser(strings.NewReader(`{"id":"chatcmpl_t36","object":"chat.completion","model":"gpt-5.6-sol",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`)),
	}
}

func (u *v06T36Upstream) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	return u.respond(req), nil
}

func (u *v06T36Upstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(req), nil
}

func (u *v06T36Upstream) snapshotPaths() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.paths...)
}

// TestV06T36MessagesForceChatCompletionsRouteBillsOnce joins the native Messages
// handler, the real OpenAI gateway service, an API-key account whose capability
// gate is force_chat_completions, an in-memory upstream, and the real usage
// billing repository. This is a capability-gated route, not a retry from
// Responses. Each Messages request must reach /chat/completions. A replay with
// the same upstream request ID must add no usage row, no dedup row, and no debit.
func TestV06T36MessagesForceChatCompletionsRouteBillsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client := isolatedSuiteClient(t)
	driver, ok := client.Driver().(interface{ DB() *sql.DB })
	require.True(t, ok)
	sqlDB := driver.DB()

	user := mustCreateUser(t, client, &service.User{Email: "t36-" + uuid.NewString() + "@example.invalid", Balance: 10})
	account := mustCreateAccount(t, client, &service.Account{Name: "t36-chat", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Priority: 1,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"},
		Extra:       map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)}})

	group := mustCreateGroup(t, client, &service.Group{Name: "t36-" + uuid.NewString(), Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, AllowMessagesDispatch: true})
	mustBindAccountToGroup(t, client, account.ID, group.ID, 1)
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "sk-t36-" + uuid.NewString(), Name: "t36"})

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeStandard
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 1

	upstream := &v06T36Upstream{}
	billingCacheSvc := service.NewBillingCacheService(nil, NewUserRepository(client, sqlDB), nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	gatewaySvc := service.NewOpenAIGatewayService(
		NewAccountRepository(client, sqlDB, nil), NewUsageLogRepository(client, sqlDB), NewUsageBillingRepository(client, sqlDB), nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	h := handler.NewOpenAIGatewayHandler(
		gatewaySvc,
		service.NewConcurrencyService(nil),
		billingCacheSvc,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, cfg,
	)

	postMessages := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"gpt-5.6-sol","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID:      apiKey.ID,
			GroupID: &group.ID,
			User:    &service.User{ID: user.ID, Status: service.StatusActive},
			Group:   group,
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 0})
		h.Messages(c)
		return rec
	}

	rec := postMessages()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "message", gjson.GetBytes(rec.Body.Bytes(), "type").String())
	require.Equal(t, []string{"/v1/chat/completions"}, upstream.snapshotPaths(), "Chat-only account must dispatch to chat completions only")

	var usageRows int
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs WHERE account_id = $1", account.ID).Scan(&usageRows))
	require.Equal(t, 1, usageRows, "exactly one usage row for the Chat-only attempt")
	var requestID string
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT request_id FROM usage_logs WHERE account_id = $1", account.ID).Scan(&requestID))
	require.Equal(t, "req-t36-ok", requestID, "usage request_id reads back as the synthetic upstream ID")
	var dedupRows int
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_billing_dedup WHERE request_id = $1 AND api_key_id = $2", requestID, apiKey.ID).Scan(&dedupRows))
	require.Equal(t, 1, dedupRows, "exactly one billing dedup row for the Chat-only attempt")

	var charged float64
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COALESCE(SUM(actual_cost), 0)::float8 FROM usage_logs WHERE account_id = $1", account.ID).Scan(&charged))
	require.Positive(t, charged, "Chat-only success must produce a real debit")
	var balance float64
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT balance::float8 FROM users WHERE id = $1", user.ID).Scan(&balance))
	require.InDelta(t, 10-charged, balance, 1e-9, "user balance must drop by the billed actual_cost")

	// Replay: a second Messages request reaches the same Chat route. The upstream
	// returns the same X-Request-Id, so the billing dedup key must block a second
	// usage row, a second dedup row, and a second debit.
	replay := postMessages()
	require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())
	require.Equal(t, []string{"/v1/chat/completions", "/v1/chat/completions"}, upstream.snapshotPaths(), "replay must also dispatch to chat completions")

	var usageRowsAfter int
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs WHERE account_id = $1", account.ID).Scan(&usageRowsAfter))
	require.Equal(t, 1, usageRowsAfter, "same request ID replay must add no usage row")
	var dedupRowsAfter int
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_billing_dedup WHERE request_id = $1 AND api_key_id = $2", requestID, apiKey.ID).Scan(&dedupRowsAfter))
	require.Equal(t, 1, dedupRowsAfter, "same request ID replay must add no dedup row")
	var balanceAfter float64
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT balance::float8 FROM users WHERE id = $1", user.ID).Scan(&balanceAfter))
	require.InDelta(t, balance, balanceAfter, 1e-9, "same request ID replay must not change the user balance")
}
