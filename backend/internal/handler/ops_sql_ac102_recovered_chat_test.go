package handler

import (
	"context"
	"database/sql/driver"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// opsSQLCapture records the driver value bound to one INSERT placeholder and
// accepts it, so the test can assert the bound SQL arguments by position.
type opsSQLCapture struct{ dst *driver.Value }

func (c opsSQLCapture) Match(v driver.Value) bool {
	*c.dst = v
	return true
}

// TestOpsSQLAC102RecoveredChat429BindsPrimaryAttribution drives a recovered
// pre-output Chat 429 through the real opsRepository INSERT with sqlmock, so
// the bound account_id and upstream_errors come from the SQL arguments.
func TestOpsSQLAC102RecoveredChat429BindsPrimaryAttribution(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		apiOrigin   = "https://ac102-sql-upstream.invalid"
		requestBody = `{"model":"gpt-5.4","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"routing prompt"}]}`
		responses   = `data: {"type":"response.completed","response":{"id":"resp_sql","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"routing reply"}]}],"usage":{"input_tokens":21,"output_tokens":8}}}` + "\n\n"
		rejection   = `{"error":{"type":"invalid_request_error","message":"fixture rejects input"}}`
		primaryID   = int64(10311)
		secondaryID = int64(10312)
		apiCred     = "fixture-api-credential"
	)

	account := service.Account{ID: primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
		Credentials: map[string]any{"api_key": apiCred, "base_url": apiOrigin},
		Extra: map[string]any{
			openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
			openai_compat.ExtraKeyResponsesSupported: false,
		},
	}
	backup := account
	backup.ID, backup.Priority = secondaryID, 1
	backup.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)}

	steps := map[int64][]streamBillingUpstreamStep{
		primaryID:   {{body: rejection, status: http.StatusTooManyRequests}},
		secondaryID: {{body: responses}},
	}
	upstream := &ac102RoutingUpstream{streamBillingUpstream: newStreamBillingUpstream(steps)}
	usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
	cfg := &config.Config{}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 2
	cache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
	t.Cleanup(cache.Stop)
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account, backup}},
		usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, cache, upstream, &service.DeferredService{},
		nil, nil, nil, nil, nil, nil, nil,
	)
	h := NewOpenAIGatewayHandler(gateway, concurrency, cache, &service.APIKeyService{}, nil, nil, nil, cfg)
	group := &service.Group{ID: 10313, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, AllowMessagesDispatch: true}
	user := &service.User{ID: 10314, Balance: 10, Concurrency: 1, Status: service.StatusActive}
	key := &service.APIKey{ID: 10315, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}

	// Real repository over sqlmock: no PostgreSQL, no network.
	sqlDB, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	resetOpsErrorLoggerStateForTest(t)
	t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })
	opsCfg := &config.Config{}
	opsCfg.Ops.Enabled = true
	ops := service.NewOpsService(repository.NewOpsRepository(sqlDB), nil, opsCfg, nil, nil, nil, nil, nil, nil, nil, nil)

	const insertArgs = 37
	captured := make([]driver.Value, insertArgs)
	matchers := make([]driver.Value, insertArgs)
	for i := range matchers {
		matchers[i] = opsSQLCapture{dst: &captured[i]}
	}
	mock.ExpectQuery(regexp.QuoteMeta("INSERT INTO ops_error_logs")).
		WithArgs(matchers...).
		WillReturnRows(sqlmock.NewRows([]string{"id"}).AddRow(int64(1)))

	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.Use(func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
	})
	router.POST("/v1/messages", h.Messages)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(requestBody)))

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Len(t, upstream.requests, 2, "one pre-output account switch")
	require.True(t, StopOpsErrorLogWorkers(), "logger workers must drain before SQL assertions")
	require.NoError(t, mock.ExpectationsWereMet())

	text := func(i int) string { return fmt.Sprint(captured[i]) }
	// Column order follows insertOpsErrorLogSQL: account_id is $5, status_code $21,
	// error_message $24, error_body $25, upstream_status_code $28,
	// upstream_error_message $29, upstream_error_detail $30, upstream_errors $31.
	require.EqualValues(t, primaryID, captured[4], "bound account_id is the failed primary")
	require.Equal(t, "/v1/messages", text(9))
	require.EqualValues(t, http.StatusTooManyRequests, captured[27], "bound upstream_status_code")
	require.Contains(t, text(23), "Recovered upstream error")
	require.NotEmpty(t, text(30))
	attempts := gjson.Parse(text(30)).Array()
	require.Len(t, attempts, 1, "one failed attempt bound")
	require.EqualValues(t, primaryID, attempts[0].Get("account_id").Int())
	require.EqualValues(t, http.StatusTooManyRequests, attempts[0].Get("upstream_status_code").Int())
	require.Equal(t, "failover", attempts[0].Get("kind").String())
	for _, i := range []int{23, 24, 28, 29, 30} {
		require.NotContains(t, text(i), "routing prompt")
		require.NotContains(t, text(i), apiCred)
	}
}
