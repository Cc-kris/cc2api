//go:build integration

package handler

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokCredentialOpsPGBindingRepo struct {
	grokMediaCredentialBindingRepo
	accountID int64
}

func (r grokCredentialOpsPGBindingRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*service.GrokVideoTaskBinding, error) {
	return &service.GrokVideoTaskBinding{AccountID: r.accountID}, nil
}

// AC75 media slice: the real media handlers (create/status/content) write their
// credential-exhaustion outcome to the SQL Ops error log and the production Ops
// read API returns the same row with provider-health semantics.
func TestGrokMediaCredentialOpsPGPersistsAndReadsBack(t *testing.T) {
	db := openAC149BillingPostgres(t)
	for _, tc := range []struct {
		name         string
		endpoint     service.GrokMediaEndpoint
		reason       service.GatewayFailureReason
		selected     []int64
		mutated      []int64
		scope        service.GatewayFailureScope
		accountCount int64
	}{
		// A provider-level configuration failure stops before any credential write.
		{"create/provider_stop", service.GrokMediaEndpointVideosGenerations, service.GrokCredentialReasonProviderConfig, []int64{1}, nil, service.GatewayFailureScopeProvider, 3},
		{"create/account_exhaustion", service.GrokMediaEndpointVideosGenerations, service.GrokCredentialReasonMissing, []int64{1, 2}, []int64{1, 2}, service.GatewayFailureScopeAccount, 3},
		{"status/owner", service.GrokMediaEndpointVideoStatus, service.GrokCredentialReasonMissing, []int64{2}, []int64{2}, service.GatewayFailureScopeAccount, 3},
		{"content/owner", service.GrokMediaEndpointVideoContent, service.GrokCredentialReasonMissing, []int64{2}, []int64{2}, service.GatewayFailureScopeAccount, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runGrokMediaCredentialOpsPG(t, db, tc.endpoint, tc.reason, tc.selected, tc.mutated, tc.scope, tc.accountCount)
		})
	}
}

func runGrokMediaCredentialOpsPG(
	t *testing.T,
	db *sql.DB,
	endpoint service.GrokMediaEndpoint,
	reason service.GatewayFailureReason,
	wantSelected []int64,
	wantMutated []int64,
	wantScope service.GatewayFailureScope,
	accountCount int64,
) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	resetOpsErrorLoggerStateForTest(t)
	t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })

	ops := service.NewOpsService(repository.NewOpsRepository(db), nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

	var selected []int64
	cache := &concurrencyCacheMock{
		acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(_ context.Context, id int64, _ int, _ string) (bool, error) {
			selected = append(selected, id)
			return true, nil
		},
	}
	requestID := "grok-media-ops-pg-" + uuid.NewString()
	group, repo, accountIDs := seedGrokCredentialOpsAccounts(t, db, requestID, make([]map[string]any, accountCount),
		map[string]any{service.GrokMediaEligibleExtraKey: true})
	groupID := group.ID
	translateIDs := func(ordinals []int64) []int64 {
		var ids []int64
		for _, ordinal := range ordinals {
			ids = append(ids, accountIDs[ordinal-1])
		}
		return ids
	}
	wantSelected = translateIDs(wantSelected)
	wantMutated = translateIDs(wantMutated)
	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Gateway.FailoverOnAnyError = reason != service.GrokCredentialReasonMissing
	cfg.Gateway.FailoverSameAccountRetries = 2
	concurrency := service.NewConcurrencyService(cache)
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	usage := &streamBillingUsageLogRepo{}
	// No upstream transport: credential-stage failures stop before inference.
	bindings := grokCredentialOpsPGBindingRepo{
		grokMediaCredentialBindingRepo: grokMediaCredentialBindingRepo{UsageLogRepository: usage},
		accountID:                      accountIDs[1],
	}
	gateway := service.NewOpenAIGatewayService(repo, bindings, nil, nil, nil, nil, nil,
		cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billing, nil,
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	if reason != service.GrokCredentialReasonProviderConfig {
		gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
	}
	h := &OpenAIGatewayHandler{gatewayService: gateway, billingCacheService: billing,
		apiKeyService: &service.APIKeyService{}, cfg: cfg, imageLimiter: &imageConcurrencyLimiter{}, maxAccountSwitches: 1,
		concurrencyHelper: NewConcurrencyHelper(concurrency, SSEPingFormatNone, time.Second),
	}

	const taskID = "task-fixture"
	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops), func(c *gin.Context) {
		c.Header("X-Request-Id", requestID)
		c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
			ID: 2, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: service.PlatformGrok,
				AllowImageGeneration: true, FailoverOnAnyError: true}, User: &service.User{ID: 3, Status: service.StatusActive},
		})
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 3, Concurrency: 1})
		c.Next()
	})
	router.POST("/v1/videos/generations", h.GrokVideoGeneration)
	router.GET("/v1/videos/:request_id", h.GrokVideoStatus)
	router.GET("/v1/videos/:request_id/content", h.GrokVideoContent)

	var req *http.Request
	switch endpoint {
	case service.GrokMediaEndpointVideoStatus:
		req = httptest.NewRequest(http.MethodGet, "/v1/videos/"+taskID, nil)
	case service.GrokMediaEndpointVideoContent:
		req = httptest.NewRequest(http.MethodGet, "/v1/videos/"+taskID+"/content", nil)
	default:
		req = httptest.NewRequest(http.MethodPost, "/v1/videos/generations", strings.NewReader(`{"model":"grok-imagine-video","prompt":"fixture"}`))
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	// Drain the real logger workers so the row is committed before read-back.
	require.True(t, StopOpsErrorLogWorkers(), "logger workers must drain before the read-back")

	require.Equal(t, wantSelected, selected, rec.Body.String())
	assertGrokCredentialOpsAccountStates(t, db, repo, accountIDs, wantMutated)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code, rec.Body.String())
	require.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String())
	require.Equal(t, service.GrokCredentialUnavailableClientMessage, gjson.Get(rec.Body.String(), "error.message").String())
	require.NotContains(t, rec.Body.String(), string(reason))
	require.Empty(t, usage.snapshot())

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
	require.Equal(t, req.URL.Path, requestPath)
	require.Equal(t, http.StatusServiceUnavailable, statusCode)
	require.Equal(t, wantSelected[len(wantSelected)-1], accountID, "bound account is the last attempted account")
	require.Equal(t, string(service.GatewayFailureStageAccountAuth), errorPhase)
	require.Equal(t, "provider", errorOwner)
	require.Equal(t, "gateway", errorSource)
	require.False(t, businessLimited)
	// -1 would mean NULL; 0 proves the explicit upstream status 0 was stored.
	require.Zero(t, upstreamCode)
	require.Equal(t, service.GrokCredentialUnavailableClientMessage, upstreamMessage)
	require.Equal(t, service.GrokCredentialUnavailableClientMessage, errorMessage)
	for _, secret := range []string{"fixture-ops-access", "fixture-ops-refresh", "fixture"} {
		require.NotContains(t, upstreamErrors, secret)
	}

	attempts := gjson.Parse(upstreamErrors).Array()
	require.Len(t, attempts, len(wantSelected))
	for i, attempt := range attempts {
		require.Equal(t, wantSelected[i], attempt.Get("account_id").Int())
		require.Equal(t, string(service.GatewayFailureStageAccountAuth), attempt.Get("stage").String())
		require.Equal(t, string(wantScope), attempt.Get("scope").String())
		require.Equal(t, string(reason), attempt.Get("reason").String())
		require.Zero(t, attempt.Get("upstream_status_code").Int())
		require.False(t, attempt.Get("detail").Exists())
		require.False(t, attempt.Get("upstream_request_id").Exists())
		require.False(t, attempt.Get("upstream_url").Exists())
		require.False(t, attempt.Get("upstream_response_body").Exists())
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
		ProviderHealth: true, ErrorResult: service.OpsUnifiedErrorResultFinalFailed,
	}
	listed, err := ops.GetErrorLogs(t.Context(), &filter)
	require.NoError(t, err)
	require.Equal(t, 1, listed.Total)
	require.Len(t, listed.Errors, 1)
	require.Equal(t, id, listed.Errors[0].ID)

	// Provider-health includes both upstream and account_auth phases. A row for
	// another phase with the same request id must not leak into this filter.
	_, err = db.Exec(`
INSERT INTO ops_error_logs (request_id, platform, request_path, status_code, error_phase, error_type, error_owner, error_source, created_at)
VALUES ($1, 'grok', $2, 503, 'request', 'fixture', 'client', 'gateway', NOW())`, requestID, req.URL.Path)
	require.NoError(t, err)
	listed, err = ops.GetErrorLogs(t.Context(), &filter)
	require.NoError(t, err)
	require.Equal(t, 1, listed.Total, "provider-health must not include request/client rows")
}
