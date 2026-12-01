//go:build integration

package handler

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	_ "github.com/Wei-Shaw/sub2api/ent/runtime"
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler/admin"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestGrokCredentialOpsPGPersistsAndReadsBack(t *testing.T) {
	db := openAC149BillingPostgres(t)
	for _, tc := range []struct {
		name string
		grokCredentialOpsRoute
	}{
		{"responses", grokResponsesCredentialOpsRoute()},
		{"raw_chat", grokRawChatCredentialOpsRoute()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("exhausted", func(t *testing.T) {
				runGrokCredentialOpsPG(t, db, tc.grokCredentialOpsRoute, false)
			})
			t.Run("recovered", func(t *testing.T) {
				runGrokCredentialOpsPG(t, db, tc.grokCredentialOpsRoute, true)
			})
		})
	}
}

func runGrokCredentialOpsPG(t *testing.T, db *sql.DB, route grokCredentialOpsRoute, recovered bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	resetOpsErrorLoggerStateForTest(t)
	t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })

	ops := service.NewOpsService(repository.NewOpsRepository(db), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 1
	requestID := "grok-credential-ops-pg-" + uuid.NewString()
	group, repo, firstID, secondID := seedGrokCredentialOpsTextAccounts(t, db, requestID, recovered)
	upstream := &grokCredentialOpsTransport{t: t, route: route}
	usage := &streamBillingUsageLogRepo{}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
		&service.APIKeyService{}, nil, nil, nil, cfg)

	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.POST(route.path, func(c *gin.Context) {
		c.Header("X-Request-Id", requestID)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 76003, GroupID: &group.ID, Group: group, User: &service.User{ID: 76004, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 76004})
		route.handle(h, c)
	})
	req := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.request))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	// Drain the real logger workers so the row is committed before read-back.
	require.True(t, StopOpsErrorLogWorkers(), "logger workers must drain before the read-back")

	wantStatus := http.StatusServiceUnavailable
	wantError := service.GrokCredentialUnavailableClientMessage
	wantResult := service.OpsUnifiedErrorResultFinalFailed
	failedIDs := []int64{firstID, secondID}
	if recovered {
		wantStatus = http.StatusOK
		wantError = "Recovered account authentication failure"
		wantResult = service.OpsUnifiedErrorResultRecovered
		failedIDs = failedIDs[:1]
		require.Equal(t, []int64{secondID}, upstream.calls)
		require.Equal(t, route.responseID, gjson.Get(rec.Body.String(), "id").String())
		logs := usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, secondID, logs[0].AccountID)
		require.Equal(t, 2, logs[0].InputTokens)
		require.Equal(t, 1, logs[0].OutputTokens)
	} else {
		require.Equal(t, wantError, gjson.Get(rec.Body.String(), "error.message").String())
		require.Empty(t, upstream.calls)
		require.Empty(t, usage.snapshot())
	}
	require.Equal(t, wantStatus, rec.Code, rec.Body.String())
	require.NotContains(t, rec.Body.String(), string(service.GrokCredentialReasonMissing))
	assertGrokCredentialOpsAccountStates(t, db, repo, []int64{firstID, secondID}, failedIDs)

	var rows int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&rows))
	require.Equal(t, 1, rows, "exactly one persisted row for this request")

	var (
		platform, requestPath, errorPhase, errorOwner, errorSource string
		errorMessage, upstreamMessage, upstreamErrors              string
		statusCode, upstreamCode                                   int
		accountID                                                  int64
		businessLimited                                            bool
	)
	require.NoError(t, db.QueryRow(`
SELECT platform, request_path, status_code, COALESCE(account_id, 0), error_phase, error_owner, error_source,
       is_business_limited, COALESCE(upstream_status_code, -1), COALESCE(upstream_error_message, ''),
       error_message, COALESCE(upstream_errors::text, '')
FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(
		&platform, &requestPath, &statusCode, &accountID, &errorPhase, &errorOwner, &errorSource,
		&businessLimited, &upstreamCode, &upstreamMessage, &errorMessage, &upstreamErrors))
	require.Equal(t, service.PlatformGrok, platform)
	require.Equal(t, route.path, requestPath)
	require.Equal(t, wantStatus, statusCode)
	require.Equal(t, failedIDs[len(failedIDs)-1], accountID, "bound account is the last failed attempt")
	require.Equal(t, string(service.GatewayFailureStageAccountAuth), errorPhase)
	require.Equal(t, "provider", errorOwner)
	require.Equal(t, "gateway", errorSource)
	require.False(t, businessLimited)
	// -1 would mean NULL; 0 proves the explicit upstream status 0 was stored.
	require.Zero(t, upstreamCode)
	require.Equal(t, service.GrokCredentialUnavailableClientMessage, upstreamMessage)
	require.Equal(t, wantError, errorMessage)
	require.NotContains(t, upstreamErrors, "fixture-ops-access")
	require.NotContains(t, upstreamErrors, "fixture-ops-refresh")

	attempts := gjson.Parse(upstreamErrors).Array()
	require.Len(t, attempts, len(failedIDs))
	for i, attempt := range attempts {
		require.Equal(t, failedIDs[i], attempt.Get("account_id").Int())
		require.Equal(t, string(service.GatewayFailureStageAccountAuth), attempt.Get("stage").String())
		require.Equal(t, string(service.GrokCredentialReasonMissing), attempt.Get("reason").String())
		require.Zero(t, attempt.Get("upstream_status_code").Int())
	}

	// Read back through the production Ops read API as well.
	var id int64
	require.NoError(t, db.QueryRow(`SELECT id FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&id))
	detail, err := ops.GetErrorLogByID(t.Context(), id)
	require.NoError(t, err)
	require.NotNil(t, detail.UpstreamStatusCode)
	require.Zero(t, *detail.UpstreamStatusCode)
	require.Equal(t, service.GrokCredentialUnavailableClientMessage, detail.UpstreamErrorMessage)
	require.JSONEq(t, upstreamErrors, detail.UpstreamErrors)

	filter := service.OpsErrorLogFilter{
		RequestID: requestID, Platform: service.PlatformGrok, Owner: "provider",
		ProviderHealth: true, ErrorResult: wantResult,
	}
	listed, err := ops.GetErrorLogs(t.Context(), &filter)
	require.NoError(t, err)
	require.Equal(t, 1, listed.Total)
	require.Len(t, listed.Errors, 1)
	require.Equal(t, id, listed.Errors[0].ID)

	if recovered {
		filter.ProviderHealth = false
		filter.ErrorResult = ""
		listed, err := ops.GetErrorLogs(t.Context(), &filter)
		require.NoError(t, err)
		require.Zero(t, listed.Total, "generic request errors must exclude recovered successes")
	}
}

func seedGrokCredentialOpsAccounts(t *testing.T, db *sql.DB, name string, credentials []map[string]any, extra map[string]any) (*service.Group, service.AccountRepository, []int64) {
	t.Helper()
	group := &service.Group{Platform: service.PlatformGrok, Status: service.StatusActive}
	require.NoError(t, db.QueryRowContext(t.Context(), `INSERT INTO groups (name, platform) VALUES ($1, 'grok') RETURNING id`, name).Scan(&group.ID))
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), `DELETE FROM groups WHERE id = $1`, group.ID)
		require.NoError(t, err)
	})
	if extra == nil {
		extra = map[string]any{}
	}
	encodedExtra, err := json.Marshal(extra)
	require.NoError(t, err)
	ids := make([]int64, len(credentials))
	for i, values := range credentials {
		if values == nil {
			values = map[string]any{}
		}
		encoded, err := json.Marshal(values)
		require.NoError(t, err)
		priority := i + 1
		var id int64
		require.NoError(t, db.QueryRowContext(t.Context(), `
			INSERT INTO accounts (name, platform, type, status, priority, schedulable, concurrency, credentials, extra)
			VALUES ($1, 'grok', 'oauth', 'active', $2, TRUE, 1, $3::jsonb, $4::jsonb) RETURNING id`, name, priority, string(encoded), string(encodedExtra)).Scan(&id))
		t.Cleanup(func() {
			_, err := db.ExecContext(context.Background(), `DELETE FROM accounts WHERE id = $1`, id)
			require.NoError(t, err)
		})
		_, err = db.ExecContext(t.Context(), `INSERT INTO account_groups (account_id, group_id, priority) VALUES ($1, $2, $3)`, id, group.ID, priority)
		require.NoError(t, err)
		ids[i] = id
	}
	client := dbent.NewClient(dbent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	return group, repository.NewAccountRepository(client, db, nil), ids
}

func seedGrokCredentialOpsTextAccounts(t *testing.T, db *sql.DB, name string, recovered bool) (*service.Group, service.AccountRepository, int64, int64) {
	t.Helper()
	credentials := make([]map[string]any, 2)
	if recovered {
		credentials[1] = grokCredentialOpsFixtureCredentials()
	}
	group, repo, ids := seedGrokCredentialOpsAccounts(t, db, name, credentials, nil)
	return group, repo, ids[0], ids[1]
}

func assertGrokCredentialOpsAccountStates(t *testing.T, db *sql.DB, repo service.AccountRepository, ids, failed []int64) {
	t.Helper()
	for _, id := range ids {
		account, err := repo.GetByID(t.Context(), id)
		require.NoError(t, err)
		var outboxCount int
		require.NoError(t, db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM scheduler_outbox WHERE account_id = $1 AND event_type = $2`, id, service.SchedulerOutboxEventAccountChanged).Scan(&outboxCount))
		if !slices.Contains(failed, id) {
			require.True(t, account.IsSchedulable())
			require.Zero(t, outboxCount)
			continue
		}
		require.Equal(t, service.StatusError, account.Status)
		require.False(t, account.Schedulable)
		require.Equal(t, string(service.GrokCredentialReasonMissing), account.ErrorMessage)
		require.Equal(t, 1, outboxCount)
	}
}

func TestGrokWSCredentialOpsPGPersistsAndReadsBack(t *testing.T) {
	db := openAC149BillingPostgres(t)
	t.Run("exhausted", func(t *testing.T) { runGrokWSCredentialOpsPG(t, db, false) })
	t.Run("recovered", func(t *testing.T) { runGrokWSCredentialOpsPG(t, db, true) })
}

func runGrokWSCredentialOpsPG(t *testing.T, db *sql.DB, recovered bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	resetOpsErrorLoggerStateForTest(t)
	t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })

	cfg := &config.Config{RunMode: config.RunModeSimple}
	requestID := "grok-ws-credential-pg-" + uuid.NewString()
	group, repo, firstID, secondID := seedGrokCredentialOpsTextAccounts(t, db, requestID, recovered)
	route := grokResponsesCredentialOpsRoute()
	route.response = "data: {\"type\":\"response.completed\",\"response\":{" +
		`"id":"resp_ops_recovered","model":"grok-4.5","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}}` + "\n\n"
	upstream := &grokCredentialOpsTransport{t: t, route: route, responseContentType: "text/event-stream"}
	wantFailed := []int64{firstID, secondID}
	wantStatus := http.StatusServiceUnavailable
	wantMessage := service.GrokCredentialUnavailableClientMessage
	wantResult := service.OpsUnifiedErrorResultFinalFailed
	if recovered {
		wantFailed = wantFailed[:1]
		wantStatus = http.StatusSwitchingProtocols
		wantMessage = "Recovered account authentication failure"
		wantResult = service.OpsUnifiedErrorResultRecovered
	}
	usage := &streamBillingUsageLogRepo{}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	})
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing,
		&service.APIKeyService{}, nil, nil, nil, cfg)
	ops := service.NewOpsService(repository.NewOpsRepository(db), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	handlerDone := make(chan struct{})
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.GET("/openai/v1/responses", func(c *gin.Context) {
		c.Header("X-Request-Id", requestID)
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 77003, GroupID: &group.ID, Group: group, User: &service.User{ID: 77004, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 77004, Concurrency: 1})
		h.ResponsesWebSocket(c)
	})
	server := newInMemoryHTTPServerHandle(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(handlerDone)
		router.ServeHTTP(w, req)
	}))
	conn := dialOpenAIWSTestClientWithHTTP(t, server.URL, server.Client)
	defer conn.CloseNow()
	writeOpenAIWSTestPayload(t, conn, `{"type":"response.create","model":"grok-4.5","input":"hello","stream":true}`)
	kind, frame, err := readOpenAIWSTestMessage(t, conn)
	if recovered {
		require.NoError(t, err)
		require.Equal(t, coderws.MessageText, kind)
		require.Equal(t, "response.completed", gjson.GetBytes(frame, "type").String())
		require.Equal(t, route.responseID, gjson.GetBytes(frame, "response.id").String())
		_, _, err = readOpenAIWSTestMessage(t, conn)
		require.Equal(t, coderws.StatusNormalClosure, coderws.CloseStatus(err))
	} else {
		var closed coderws.CloseError
		require.ErrorAs(t, err, &closed)
		require.Equal(t, coderws.StatusTryAgainLater, closed.Code)
		require.Equal(t, service.GrokCredentialUnavailableClientMessage, closed.Reason)
	}
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("WebSocket handler and Ops middleware did not return")
	}
	require.True(t, StopOpsErrorLogWorkers())
	assertGrokCredentialOpsAccountStates(t, db, repo, []int64{firstID, secondID}, wantFailed)
	if recovered {
		require.Equal(t, []int64{secondID}, upstream.calls)
		logs := usage.snapshot()
		require.Len(t, logs, 1)
		require.Equal(t, secondID, logs[0].AccountID)
		require.Equal(t, 2, logs[0].InputTokens)
		require.Equal(t, 1, logs[0].OutputTokens)
	} else {
		require.Empty(t, upstream.calls)
		require.Empty(t, usage.snapshot())
	}

	var count, status, upstreamStatus int
	var accountID int64
	var phase, message, attemptsJSON string
	require.NoError(t, db.QueryRowContext(t.Context(), `
SELECT count(*) OVER (), status_code, upstream_status_code, account_id, error_phase, error_message, upstream_errors::text
FROM ops_error_logs WHERE request_id = $1`, requestID).Scan(&count, &status, &upstreamStatus, &accountID, &phase, &message, &attemptsJSON))
	require.Equal(t, 1, count)
	require.Equal(t, wantStatus, status)
	require.Zero(t, upstreamStatus)
	require.Equal(t, wantFailed[len(wantFailed)-1], accountID)
	require.Equal(t, string(service.GatewayFailureStageAccountAuth), phase)
	require.Equal(t, wantMessage, message)
	require.NotContains(t, attemptsJSON, "fixture-ops-access")
	require.NotContains(t, attemptsJSON, "fixture-ops-refresh")
	attempts := gjson.Parse(attemptsJSON).Array()
	require.Len(t, attempts, len(wantFailed))
	for i, id := range wantFailed {
		require.Equal(t, id, attempts[i].Get("account_id").Int())
		require.Equal(t, string(service.GatewayFailureStageAccountAuth), attempts[i].Get("stage").String())
		require.Equal(t, string(service.GrokCredentialReasonMissing), attempts[i].Get("reason").String())
		require.False(t, attempts[i].Get("detail").Exists())
	}
	listed, err := ops.GetErrorLogs(t.Context(), &service.OpsErrorLogFilter{
		RequestID: requestID, Platform: service.PlatformGrok, Owner: "provider", ProviderHealth: true,
		ErrorResult: wantResult,
	})
	require.NoError(t, err)
	require.Equal(t, 1, listed.Total)
	verifyGrokUnifiedCredentialOpsAPI(t, ops, requestID, wantResult, listed.Errors[0].ID, accountID, len(wantFailed))
}

func verifyGrokUnifiedCredentialOpsAPI(t *testing.T, ops *service.OpsService, requestID, result string, id, accountID int64, attemptCount int) {
	t.Helper()
	h := admin.NewOpsHandler(ops)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin) })
	const path = "/api/v1/admin/ops/unified-errors"
	router.GET(path, h.GetUnifiedErrors)
	router.GET(path+"/:id", h.GetUnifiedErrorByID)
	get := func(path string) string {
		t.Helper()
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		return rec.Body.String()
	}

	query := url.Values{
		"request_id":          {requestID},
		"error_results":       {result},
		"error_categories":    {service.OpsErrorCategoryUpstream},
		"error_subcategories": {string(service.GatewayFailureStageAccountAuth)},
	}
	list := get(path + "?" + query.Encode())
	require.EqualValues(t, 1, gjson.Get(list, "data.total").Int())
	require.Equal(t, id, gjson.Get(list, "data.items.0.id").Int())
	require.Equal(t, result, gjson.Get(list, "data.items.0.error_result").String())
	require.Equal(t, "account_auth", gjson.Get(list, "data.items.0.error_subcategory").String())
	otherResult := service.OpsUnifiedErrorResultRecovered
	if result == otherResult {
		otherResult = service.OpsUnifiedErrorResultFinalFailed
	}
	query.Set("error_results", otherResult)
	require.Zero(t, gjson.Get(get(path+"?"+query.Encode()), "data.total").Int())

	detail := get(fmt.Sprintf("%s/%d", path, id))
	require.Equal(t, result, gjson.Get(detail, "data.conclusion.error_result").String())
	require.Equal(t, requestID, gjson.Get(detail, "data.request_chain.request_id").String())
	require.Equal(t, accountID, gjson.Get(detail, "data.request_chain.upstream_account.id").Int())
	status := gjson.Get(detail, "data.raw_record.error_log.upstream_status_code")
	require.True(t, status.Exists())
	require.Zero(t, status.Int())
	attempts := gjson.Get(detail, "data.raw_record.upstream_errors").String()
	require.Len(t, gjson.Parse(attempts).Array(), attemptCount)
	require.NotContains(t, detail, "fixture-ops-access")
	require.NotContains(t, detail, "fixture-ops-refresh")
	t.Logf("AC75_BROWSER_LIST %s %s", result, list)
	t.Logf("AC75_BROWSER_DETAIL %s %s", result, detail)
}
