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
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// v06AC136Upstream returns a buffered non-JSON 2xx for badAccount and a valid
// Responses completion for every other account. Calls are recorded in order.
type v06AC136Upstream struct {
	mu         sync.Mutex
	badAccount int64
	calls      []int64
}

const v06AC136RawMarker = "AC136_RAW_INVALID_2XX"

func (u *v06AC136Upstream) record(accountID int64) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls = append(u.calls, accountID)
}

func (u *v06AC136Upstream) respond(accountID int64) *http.Response {
	u.record(accountID)
	if accountID == u.badAccount {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/plain"}},
			Body:       io.NopCloser(strings.NewReader(v06AC136RawMarker + ` {"usage":{"input_tokens":99,"output_tokens":99}}`)),
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{"req-ac136-ok"}},
		Body:       io.NopCloser(strings.NewReader(`{"id":"resp_ok","object":"response","status":"completed","usage":{"input_tokens":1,"output_tokens":1}}`)),
	}
}

func (u *v06AC136Upstream) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	return u.respond(accountID), nil
}

func (u *v06AC136Upstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(accountID), nil
}

func (u *v06AC136Upstream) snapshotCalls() []int64 {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]int64(nil), u.calls...)
}

// TestV06AC136CompactInvalid2xxFailoverBillsOnce joins the real Compact handler,
// the real OpenAI gateway service, real account rows, and the real usage billing
// repository on an isolated database. The first account returns an invalid 2xx,
// the second succeeds, and exactly one usage row and one billing dedup row must
// exist for the successful attempt.
func TestV06AC136CompactInvalid2xxFailoverBillsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := isolatedSuiteClient(t)
	driver, ok := client.Driver().(interface{ DB() *sql.DB })
	require.True(t, ok)
	sqlDB := driver.DB()

	user := mustCreateUser(t, client, &service.User{Email: "ac136-" + uuid.NewString() + "@example.invalid", Balance: 10})
	bad := mustCreateAccount(t, client, &service.Account{Name: "ac136-bad", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Priority: 1,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"}})
	good := mustCreateAccount(t, client, &service.Account{Name: "ac136-good", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Priority: 2,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"}})

	group := mustCreateGroup(t, client, &service.Group{Name: "ac136-" + uuid.NewString(), Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1})
	mustBindAccountToGroup(t, client, bad.ID, group.ID, 1)
	mustBindAccountToGroup(t, client, good.ID, group.ID, 2)

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeStandard
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 1

	upstream := &v06AC136Upstream{badAccount: bad.ID}
	billingCacheSvc := service.NewBillingCacheService(nil, NewUserRepository(client, sqlDB), nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	accountRepo := NewAccountRepository(client, sqlDB, nil)
	usageLogRepo := NewUsageLogRepository(client, sqlDB)
	usageBillingRepo := NewUsageBillingRepository(client, sqlDB)

	gatewaySvc := service.NewOpenAIGatewayService(
		accountRepo, usageLogRepo, usageBillingRepo, nil, nil, nil, nil, cfg, nil, nil,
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

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses/compact", strings.NewReader(`{"model":"gpt-5.6-sol","input":"hello"}`)).WithContext(ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "sk-ac136-" + uuid.NewString(), Name: "ac136"})
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID:      apiKey.ID,
		GroupID: &group.ID,
		User:    &service.User{ID: user.ID, Status: service.StatusActive},
		Group:   group,
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 0})
	h.Responses(c)

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{bad.ID, good.ID}, upstream.snapshotCalls(), "one failover after the invalid 2xx")
	require.Equal(t, "resp_ok", gjson.GetBytes(rec.Body.Bytes(), "id").String())
	require.NotContains(t, rec.Body.String(), v06AC136RawMarker)

	var usageRows, dedupRows int
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs WHERE account_id = $1", good.ID).Scan(&usageRows))
	require.Equal(t, 1, usageRows, "exactly one usage row for the successful account")
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs WHERE account_id = $1", bad.ID).Scan(&usageRows))
	require.Equal(t, 0, usageRows, "no usage row for the invalid 2xx attempt")
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_billing_dedup").Scan(&dedupRows))
	require.Equal(t, 1, dedupRows, "exactly one billing dedup row")

	var charged float64
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COALESCE(SUM(actual_cost), 0)::float8 FROM usage_logs WHERE account_id = $1", good.ID).Scan(&charged))
	require.Positive(t, charged, "successful attempt must produce a real debit")
	var balance float64
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT balance::float8 FROM users WHERE id = $1", user.ID).Scan(&balance))
	require.InDelta(t, 10-charged, balance, 1e-9, "user balance must drop by the billed actual_cost")
}
