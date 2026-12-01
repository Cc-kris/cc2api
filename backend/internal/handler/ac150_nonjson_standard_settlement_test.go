package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// TestOpenAIResponses_AC150NonJSON2xxOrdinaryAndPassthroughSettlement covers the
// V06-AC150 residual the earlier handler test left open:
//   - ordinary (non-passthrough) /v1/responses, not only openai_passthrough;
//   - a standard-mode gateway so RecordUsage reaches applyUsageBilling, proving
//     the failed primary is not billed and the backup is settled exactly once.
//
// The fake upstream is in-process; handles use the reserved .invalid base_url
// and every account returns a synthetic text/plain body.
func TestOpenAIResponses_AC150NonJSON2xxOrdinaryAndPassthroughSettlement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		primaryID   = int64(15111)
		secondaryID = int64(15112)
		rawSecret   = "<html>ac150 ordinary raw text/plain secret-marker</html>"
		okResp      = `{"id":"resp_ac150_settle","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered"}]}],"usage":{"input_tokens":21,"output_tokens":9,"total_tokens":30}}`
	)

	for _, tc := range []struct {
		name        string
		passthrough bool
		auth        string
	}{
		{name: "ordinary oauth", auth: service.AccountTypeOAuth},
		{name: "ordinary apikey", auth: service.AccountTypeAPIKey},
		{name: "passthrough oauth", passthrough: true, auth: service.AccountTypeOAuth},
		{name: "passthrough apikey", passthrough: true, auth: service.AccountTypeAPIKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds := func(key string) map[string]any {
				if tc.auth == service.AccountTypeOAuth {
					return map[string]any{"access_token": key}
				}
				return map[string]any{"api_key": key, "base_url": "https://ac150-settle.invalid"}
			}
			extra := map[string]any{}
			if tc.passthrough {
				extra["openai_passthrough"] = true
			}
			primary := service.Account{
				ID: primaryID, Name: "ac150-settle-primary", Platform: service.PlatformOpenAI, Type: tc.auth,
				Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
				Credentials: creds("synthetic-primary"), Extra: extra,
			}
			backup := primary
			backup.ID, backup.Name, backup.Priority, backup.Credentials = secondaryID, "ac150-settle-backup", 1, creds("synthetic-backup")

			upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
				primaryID:   {{status: http.StatusOK, body: rawSecret}},
				secondaryID: {{status: http.StatusOK, body: okResp}},
			})
			// Standard mode (not RunModeSimple): RecordUsage runs applyUsageBilling.
			cfg := &config.Config{}
			cfg.Gateway.MaxAccountSwitches = 1
			eligibilityCfg := &config.Config{RunMode: config.RunModeSimple}
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligibilityCfg, nil)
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
			group := &service.Group{ID: 15113, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
			user := &service.User{ID: 15114, Status: service.StatusActive, Concurrency: 1, Balance: 10}
			key := &service.APIKey{ID: 15115, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":false,"input":"AC150 settlement synthetic"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

			h.Responses(c)

			require.Len(t, upstream.requests, 2, "one failed primary dispatch + one backup dispatch")
			require.Equal(t, primaryID, upstream.requests[0].accountID)
			require.Equal(t, secondaryID, upstream.requests[1].accountID)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, "resp_ac150_settle", gjson.Get(rec.Body.String(), "id").String())
			require.NotContains(t, rec.Body.String(), rawSecret)
			require.NotContains(t, rec.Body.String(), "ac150 ordinary raw text/plain secret-marker")

			logs := usage.snapshot()
			require.Len(t, logs, 1, "usage is reported only for the successful backup")
			require.Equal(t, secondaryID, logs[0].AccountID)
			require.Equal(t, 21, logs[0].InputTokens)
			require.Equal(t, 9, logs[0].OutputTokens)

			applied, applyCalls := billing.snapshot()
			require.Equal(t, 1, applyCalls, "exactly one settlement attempt for the whole failover")
			require.Len(t, applied, 1)
			require.Equal(t, secondaryID, applied[0].AccountID, "the settlement must belong to the backup that produced the response")
			require.Equal(t, 21, applied[0].InputTokens)
			require.Equal(t, 9, applied[0].OutputTokens)
		})
	}
}

// TestOpenAIResponses_AC150PoolNonJSON2xxRetriesSameAccount pins the pool-mode
// side of the same contract: a 502 synthesized from a non-JSON 2xx must be
// retried on the same account before any switch, and the successful retry is
// the only thing billed.
func TestOpenAIResponses_AC150PoolNonJSON2xxRetriesSameAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		primaryID = int64(15121)
		backupID  = int64(15122)
		rawSecret = "<html>ac150 pool raw text/plain secret-marker</html>"
		okResp    = `{"id":"resp_ac150_pool","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"recovered"}]}],"usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}`
	)

	primary := service.Account{
		ID: primaryID, Name: "ac150-pool-primary", Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
		Credentials: map[string]any{
			"api_key": "synthetic-pool", "base_url": "https://ac150-pool.invalid",
			"pool_mode": true, "pool_mode_retry_count": 1,
		},
	}
	backup := primary
	backup.ID, backup.Name, backup.Priority = backupID, "ac150-pool-backup", 1
	backup.Credentials = map[string]any{"api_key": "synthetic-backup", "base_url": "https://ac150-pool.invalid"}

	upstream := newStreamBillingUpstream(map[int64][]streamBillingUpstreamStep{
		primaryID: {{status: http.StatusOK, body: rawSecret}, {status: http.StatusOK, body: okResp}},
		backupID:  {{status: http.StatusOK, body: okResp}},
	})
	cfg := &config.Config{}
	cfg.Gateway.MaxAccountSwitches = 1
	eligibilityCfg := &config.Config{RunMode: config.RunModeSimple}
	billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, eligibilityCfg, nil)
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
	group := &service.Group{ID: 15123, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
	user := &service.User{ID: 15124, Status: service.StatusActive, Concurrency: 1, Balance: 10}
	key := &service.APIKey{ID: 15125, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":false,"input":"AC150 pool retry synthetic"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), key)
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})

	h.Responses(c)

	require.Len(t, upstream.requests, 2, "pool-mode non-JSON 502 must retry before switching")
	require.Equal(t, primaryID, upstream.requests[0].accountID)
	require.Equal(t, primaryID, upstream.requests[1].accountID, "the retry must stay on the same pool account")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, "resp_ac150_pool", gjson.Get(rec.Body.String(), "id").String())
	require.NotContains(t, rec.Body.String(), rawSecret)

	logs := usage.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, primaryID, logs[0].AccountID)
	applied, applyCalls := billing.snapshot()
	require.Equal(t, 1, applyCalls)
	require.Len(t, applied, 1)
	require.Equal(t, primaryID, applied[0].AccountID)
}
