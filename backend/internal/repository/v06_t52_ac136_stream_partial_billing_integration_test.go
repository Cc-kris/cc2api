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
)

// v06T52Upstream answers every dispatch with a fixed SSE body and X-Request-Id.
// The handler runs with a nil usage worker pool, so usage submission is inline
// and synchronous. Asserts after the request return are therefore not racing
// an async worker.
type v06T52Upstream struct {
	mu        sync.Mutex
	body      string
	requestID string
	calls     int
}

const v06T52Delta = "T52_PARTIAL_DELTA"

func (u *v06T52Upstream) respond() *http.Response {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.calls++
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{u.requestID}},
		Body:       io.NopCloser(strings.NewReader(u.body)),
	}
}

func (u *v06T52Upstream) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	return u.respond(), nil
}

func (u *v06T52Upstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(), nil
}

func (u *v06T52Upstream) dispatches() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

// v06T52Created is the non-terminal prefix: created event plus one text delta.
// Usage is not extracted from non-terminal events, so this prefix carries none.
const v06T52Created = "event: response.created\n" +
	"data: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_t52\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"gpt-5.6-sol\"}}\n\n" +
	"event: response.output_text.delta\n" +
	"data: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"msg_t52\",\"output_index\":0,\"content_index\":0,\"delta\":\"" + v06T52Delta + "\"}\n\n"

// v06T52Completed is the terminal event that carries the only observable usage.
const v06T52Completed = "event: response.completed\n" +
	"data: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_t52\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-5.6-sol\",\"usage\":{\"input_tokens\":5,\"output_tokens\":7}}}\n\n"

// v06T52Env holds one isolated database, one account, and one handler.
type v06T52Env struct {
	ctx      context.Context
	sqlDB    *sql.DB
	h        *handler.OpenAIGatewayHandler
	user     *service.User
	apiKey   *service.APIKey
	group    *service.Group
	acct     *service.Account
	upstream *v06T52Upstream
}

func v06T52Setup(t *testing.T, body, requestID string) *v06T52Env {
	t.Helper()
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	client := isolatedSuiteClient(t)
	driver, ok := client.Driver().(interface{ DB() *sql.DB })
	require.True(t, ok)
	sqlDB := driver.DB()

	user := mustCreateUser(t, client, &service.User{Email: "t52-" + uuid.NewString() + "@example.invalid", Balance: 10})
	acct := mustCreateAccount(t, client, &service.Account{Name: "t52-stream", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey, Priority: 1,
		Credentials: map[string]any{"api_key": "sk-synthetic", "base_url": "https://api.example.test"}})
	group := mustCreateGroup(t, client, &service.Group{Name: "t52-" + uuid.NewString(), Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1})
	mustBindAccountToGroup(t, client, acct.ID, group.ID, 1)
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "sk-t52-" + uuid.NewString(), Name: "t52"})

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeStandard
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 1

	upstream := &v06T52Upstream{body: body, requestID: requestID}
	billingCacheSvc := service.NewBillingCacheService(nil, NewUserRepository(client, sqlDB), nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billingCacheSvc.Stop)

	gatewaySvc := service.NewOpenAIGatewayService(
		NewAccountRepository(client, sqlDB, nil), NewUsageLogRepository(client, sqlDB), NewUsageBillingRepository(client, sqlDB), nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billingCacheSvc, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	// nil usage worker pool: usage submission runs inline (see v06T52Upstream).
	h := handler.NewOpenAIGatewayHandler(
		gatewaySvc,
		service.NewConcurrencyService(nil),
		billingCacheSvc,
		service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg),
		nil, nil, nil, cfg,
	)
	return &v06T52Env{ctx: ctx, sqlDB: sqlDB, h: h, user: user, apiKey: apiKey, group: group, acct: acct, upstream: upstream}
}

// post sends one streaming Responses request through the real handler.
func (e *v06T52Env) post(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses", strings.NewReader(`{"model":"gpt-5.6-sol","input":"hello","stream":true}`)).WithContext(e.ctx)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID:      e.apiKey.ID,
		GroupID: &e.group.ID,
		User:    &service.User{ID: e.user.ID, Status: service.StatusActive},
		Group:   e.group,
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: e.user.ID, Concurrency: 0})
	e.h.Responses(c)
	return rec
}

// v06T52Ledger is the persisted billing state read back after a stage.
type v06T52Ledger struct {
	usageRequestIDs []string
	dedupRows       int
	charged         float64
	balance         float64
}

func (e *v06T52Env) ledger(t *testing.T) v06T52Ledger {
	t.Helper()
	var l v06T52Ledger
	rows, err := e.sqlDB.QueryContext(e.ctx, "SELECT request_id FROM usage_logs WHERE account_id = $1 ORDER BY request_id", e.acct.ID)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		l.usageRequestIDs = append(l.usageRequestIDs, s)
	}
	require.NoError(t, rows.Err())
	require.NoError(t, e.sqlDB.QueryRowContext(e.ctx, "SELECT COUNT(*) FROM usage_billing_dedup WHERE api_key_id = $1", e.apiKey.ID).Scan(&l.dedupRows))
	require.NoError(t, e.sqlDB.QueryRowContext(e.ctx, "SELECT COALESCE(SUM(actual_cost), 0)::float8 FROM usage_logs WHERE account_id = $1", e.acct.ID).Scan(&l.charged))
	require.NoError(t, e.sqlDB.QueryRowContext(e.ctx, "SELECT balance::float8 FROM users WHERE id = $1", e.user.ID).Scan(&l.balance))
	return l
}

// TestV06T52TerminalUsageReplayBillsOnce is the positive control. A committed
// stream ends with response.completed carrying usage. The first request bills
// once. Replaying the same synthetic request ID must add no usage row, no dedup
// row, and no debit.
func TestV06T52TerminalUsageReplayBillsOnce(t *testing.T) {
	env := v06T52Setup(t, v06T52Created+v06T52Completed, "req-t52-ok")

	rec1 := env.post(t)
	require.Equal(t, http.StatusOK, rec1.Code, rec1.Body.String())
	require.Contains(t, rec1.Body.String(), v06T52Delta)
	require.Contains(t, rec1.Body.String(), "response.completed")
	require.Equal(t, 1, env.upstream.dispatches())

	l1 := env.ledger(t)
	require.Equal(t, []string{"req-t52-ok"}, l1.usageRequestIDs, "terminal usage persists one row under the upstream request ID")
	require.Equal(t, 1, l1.dedupRows, "terminal usage writes one billing dedup row")
	require.Positive(t, l1.charged, "terminal usage must produce a positive debit")
	require.InDelta(t, 10-l1.charged, l1.balance, 1e-9, "balance drops by the billed actual_cost")

	rec2 := env.post(t)
	require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
	require.Equal(t, 2, env.upstream.dispatches(), "replay reaches the upstream again")

	l2 := env.ledger(t)
	require.Equal(t, l1.usageRequestIDs, l2.usageRequestIDs, "replay adds no usage row")
	require.Equal(t, l1.dedupRows, l2.dedupRows, "replay adds no billing dedup row")
	require.InDelta(t, l1.balance, l2.balance, 1e-9, "replay adds no debit")
}

// TestV06T52InterruptedStreamZeroObservedUsageBillsNothing pins the interrupted
// case. The upstream commits a partial stream and ends before any terminal
// event. The parser extracts usage only from terminal events
// (parseSSEUsageBytes), so this attempt has zero observable usage. The handler
// has nothing to bill, and the assertions pin zero usage, not a discarded
// observed usage. The client keeps the partial delta and gets no synthesized
// completion.
func TestV06T52InterruptedStreamZeroObservedUsageBillsNothing(t *testing.T) {
	env := v06T52Setup(t, v06T52Created, "req-t52-partial")

	rec := env.post(t)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), v06T52Delta, "committed partial output reaches the client")
	require.NotContains(t, rec.Body.String(), "response.completed", "no synthesized completion after a broken stream")
	require.Equal(t, 1, env.upstream.dispatches(), "single upstream dispatch; no continuation replay")

	l := env.ledger(t)
	require.Empty(t, l.usageRequestIDs, "no usage row: the interrupted attempt has zero observable usage")
	require.Equal(t, 0, l.dedupRows, "no billing dedup row")
	require.InDelta(t, 10.0, l.balance, 1e-9, "user balance is unchanged")
}
