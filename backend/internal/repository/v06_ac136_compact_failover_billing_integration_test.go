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
// Responses completion for every other account. The completion carries
// goodRequestID in x-request-id, which the gateway persists as request_id.
// Calls are recorded in dispatch order.
type v06AC136Upstream struct {
	mu            sync.Mutex
	badAccount    int64
	goodRequestID string
	calls         []int64
}

const v06AC136RawMarker = "AC136_RAW_INVALID_2XX"

func (u *v06AC136Upstream) setGoodRequestID(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.goodRequestID = id
}

func (u *v06AC136Upstream) respond(accountID int64) *http.Response {
	u.mu.Lock()
	u.calls = append(u.calls, accountID)
	goodRequestID := u.goodRequestID
	u.mu.Unlock()
	if accountID == u.badAccount {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/plain"}},
			Body:       io.NopCloser(strings.NewReader(v06AC136RawMarker + ` {"usage":{"input_tokens":99,"output_tokens":99}}`)),
		}
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}, "X-Request-Id": []string{goodRequestID}},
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
// repository on an isolated database. Stage 1 fails over from an invalid 2xx to
// the good account and bills once. Stage 2 replays the identical success and
// must add no usage row, no billing dedup row, and no debit. Stage 3 changes
// only the good upstream request ID and must add exactly one new row and debit.
func TestV06AC136CompactInvalid2xxFailoverBillsOnce(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	apiKey := mustCreateApiKey(t, client, &service.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "sk-ac136-" + uuid.NewString(), Name: "ac136"})

	cfg := &config.Config{}
	cfg.RunMode = config.RunModeStandard
	cfg.Default.RateMultiplier = 1
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Gateway.MaxAccountSwitches = 1

	upstream := &v06AC136Upstream{badAccount: bad.ID, goodRequestID: "req-ac136-ok"}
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

	// postCompact sends one Compact request through the real handler. Every
	// stage uses the same authenticated API key and user context.
	postCompact := func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/openai/v1/responses/compact", strings.NewReader(`{"model":"gpt-5.6-sol","input":"hello"}`)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID:      apiKey.ID,
			GroupID: &group.ID,
			User:    &service.User{ID: user.ID, Status: service.StatusActive},
			Group:   group,
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 0})
		h.Responses(c)
		return rec
	}

	// queryStrings returns the first column of every row for query.
	queryStrings := func(t *testing.T, query string, args ...any) []string {
		t.Helper()
		rows, err := sqlDB.QueryContext(ctx, query, args...)
		require.NoError(t, err)
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			out = append(out, s)
		}
		require.NoError(t, rows.Err())
		return out
	}

	// ledger is the persisted billing state read back after a stage.
	type ledger struct {
		goodRequestIDs  []string
		dedupRequestIDs []string
		goodCharged     float64
		balance         float64
	}
	readLedger := func(t *testing.T) ledger {
		t.Helper()
		var l ledger
		l.goodRequestIDs = queryStrings(t, "SELECT request_id FROM usage_logs WHERE account_id = $1 ORDER BY request_id", good.ID)
		// Dedup rows must all belong to this API key, and none may be orphaned.
		l.dedupRequestIDs = queryStrings(t, "SELECT request_id FROM usage_billing_dedup WHERE api_key_id = $1 ORDER BY request_id", apiKey.ID)
		var total int
		require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_billing_dedup").Scan(&total))
		require.Equal(t, len(l.dedupRequestIDs), total, "every billing dedup row belongs to the test API key")
		require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COALESCE(SUM(actual_cost), 0)::float8 FROM usage_logs WHERE account_id = $1", good.ID).Scan(&l.goodCharged))
		require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT balance::float8 FROM users WHERE id = $1", user.ID).Scan(&l.balance))
		return l
	}

	// Stage 1: invalid 2xx on the bad account, then one billed success on good.
	stage1Start := len(upstream.snapshotCalls())
	rec1 := postCompact(t)
	require.Equal(t, http.StatusOK, rec1.Code, rec1.Body.String())
	require.Equal(t, "resp_ok", gjson.GetBytes(rec1.Body.Bytes(), "id").String())
	require.NotContains(t, rec1.Body.String(), v06AC136RawMarker)
	stage1Dispatch := upstream.snapshotCalls()[stage1Start:]
	require.Equal(t, []int64{bad.ID, good.ID}, stage1Dispatch, "one failover after the invalid 2xx")
	require.Equal(t, 1, v06AC136CountOf(stage1Dispatch, good.ID), "good upstream dispatched exactly once in stage 1")

	var badRows int
	require.NoError(t, sqlDB.QueryRowContext(ctx, "SELECT COUNT(*) FROM usage_logs WHERE account_id = $1", bad.ID).Scan(&badRows))
	require.Equal(t, 0, badRows, "no usage row for the invalid 2xx attempt")

	l1 := readLedger(t)
	require.Equal(t, []string{"req-ac136-ok"}, l1.goodRequestIDs, "persisted usage request_id reads back as the synthetic upstream ID")
	require.Equal(t, []string{"req-ac136-ok"}, l1.dedupRequestIDs, "persisted billing dedup request_id reads back as the synthetic upstream ID")
	require.Positive(t, l1.goodCharged, "successful attempt must produce a real debit")
	require.InDelta(t, 10-l1.goodCharged, l1.balance, 1e-9, "user balance must drop by the billed actual_cost")

	// Stage 2: replay the identical success. The good upstream must be
	// dispatched again, so the gateway reaches the same request_id. Replay must
	// add no usage row, no billing dedup row, and no debit. The scheduler may or
	// may not retry the bad account, so only the good dispatch is asserted.
	stage2Start := len(upstream.snapshotCalls())
	rec2 := postCompact(t)
	require.Equal(t, http.StatusOK, rec2.Code, rec2.Body.String())
	require.Equal(t, "resp_ok", gjson.GetBytes(rec2.Body.Bytes(), "id").String())
	stage2Dispatch := upstream.snapshotCalls()[stage2Start:]
	require.Equal(t, 1, v06AC136CountOf(stage2Dispatch, good.ID), "good upstream dispatched exactly once in replay stage")

	l2 := readLedger(t)
	require.Equal(t, l1.goodRequestIDs, l2.goodRequestIDs, "replay must not add a usage row")
	require.Equal(t, l1.dedupRequestIDs, l2.dedupRequestIDs, "replay must not add a billing dedup row")
	require.InDelta(t, l1.balance, l2.balance, 1e-9, "replay must not change the user debit")

	// Stage 3: negative control. Same handler and accounts, but the good
	// upstream reports a distinct request ID. This is a new request, so it
	// must add exactly one usage row, one billing dedup row, and a positive debit.
	upstream.setGoodRequestID("req-ac136-distinct")
	stage3Start := len(upstream.snapshotCalls())
	rec3 := postCompact(t)
	require.Equal(t, http.StatusOK, rec3.Code, rec3.Body.String())
	require.Equal(t, "resp_ok", gjson.GetBytes(rec3.Body.Bytes(), "id").String())
	stage3Dispatch := upstream.snapshotCalls()[stage3Start:]
	require.Equal(t, 1, v06AC136CountOf(stage3Dispatch, good.ID), "good upstream dispatched exactly once in distinct-ID stage")

	l3 := readLedger(t)
	require.Equal(t, []string{"req-ac136-distinct", "req-ac136-ok"}, l3.goodRequestIDs, "distinct upstream ID persists as a new usage row")
	require.Equal(t, []string{"req-ac136-distinct", "req-ac136-ok"}, l3.dedupRequestIDs, "distinct upstream ID persists as a new billing dedup row")
	require.Greater(t, l3.goodCharged, l1.goodCharged, "distinct-ID stage adds a positive debit")
	require.InDelta(t, 10-l3.goodCharged, l3.balance, 1e-9, "balance drops by the cumulative billed actual_cost")
	require.Less(t, l3.balance, l2.balance, "distinct-ID debit lowers the balance below the replay balance")
}

// v06AC136CountOf returns how many times id appears in dispatch.
func v06AC136CountOf(dispatch []int64, id int64) int {
	n := 0
	for _, c := range dispatch {
		if c == id {
			n++
		}
	}
	return n
}
