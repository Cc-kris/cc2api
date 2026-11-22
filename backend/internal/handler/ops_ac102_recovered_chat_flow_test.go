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
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/repository"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// Shared AC102 fixture: a pre-output Chat 429 on the primary account recovers
// on a Responses backup through the real Messages handler and Ops logger.
const (
	ac102FlowAPIOrigin   = "https://ac102-sql-upstream.invalid"
	ac102FlowRequestBody = `{"model":"gpt-5.4","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"routing prompt"}]}`
	ac102FlowResponses   = `data: {"type":"response.completed","response":{"id":"resp_sql","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"routing reply"}]}],"usage":{"input_tokens":21,"output_tokens":8}}}` + "\n\n"
	ac102FlowRejection   = `{"error":{"type":"invalid_request_error","message":"fixture rejects input"}}`
	ac102FlowPrimaryID   = int64(10311)
	ac102FlowSecondaryID = int64(10312)
	ac102FlowAPICred     = "fixture-api-credential"
)

// ac102FlowResult carries what the sqlmock and PostgreSQL tests assert on.
type ac102FlowResult struct {
	rec      *httptest.ResponseRecorder
	upstream *ac102RoutingUpstream
}

// runAC102RecoveredChatFlow sends one non-streaming Messages request through
// the real OpenAI gateway handler with the given *sql.DB behind the Ops
// repository. requestID becomes the X-Request-Id that the Ops logger persists,
// so callers can select their own row. It does not drain the Ops workers;
// callers must call StopOpsErrorLogWorkers before reading rows back.
func runAC102RecoveredChatFlow(t *testing.T, db *sql.DB, requestID string) ac102FlowResult {
	t.Helper()
	gin.SetMode(gin.TestMode)
	account := service.Account{ID: ac102FlowPrimaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
		Credentials: map[string]any{"api_key": ac102FlowAPICred, "base_url": ac102FlowAPIOrigin},
		Extra: map[string]any{
			openai_compat.ExtraKeyResponsesMode:      string(openai_compat.ResponsesSupportModeAuto),
			openai_compat.ExtraKeyResponsesSupported: false,
		},
	}
	backup := account
	backup.ID, backup.Priority = ac102FlowSecondaryID, 1
	backup.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)}

	steps := map[int64][]streamBillingUpstreamStep{
		ac102FlowPrimaryID:   {{body: ac102FlowRejection, status: http.StatusTooManyRequests}},
		ac102FlowSecondaryID: {{body: ac102FlowResponses}},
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

	resetOpsErrorLoggerStateForTest(t)
	t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })
	opsCfg := &config.Config{}
	opsCfg.Ops.Enabled = true
	ops := service.NewOpsService(repository.NewOpsRepository(db), nil, opsCfg, nil, nil, nil, nil, nil, nil, nil, nil)

	router := gin.New()
	router.Use(OpsErrorLoggerMiddleware(ops))
	router.Use(func(c *gin.Context) {
		c.Writer.Header().Set("X-Request-Id", requestID)
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
	})
	router.POST("/v1/messages", h.Messages)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(ac102FlowRequestBody)))
	return ac102FlowResult{rec: rec, upstream: upstream}
}
