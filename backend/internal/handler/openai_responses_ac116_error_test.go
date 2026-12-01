package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpenAIResponses_AC116PassthroughWritesSingleSanitizedError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const upstreamBody = `{"error":{"type":"invalid_request_error","code":"rejected_value","param":"input","message":"synthetic upstream detail"}}`
	for _, auth := range []string{service.AccountTypeOAuth, service.AccountTypeAPIKey} {
		for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden} {
			t.Run(auth+"/"+http.StatusText(status), func(t *testing.T) {
				credentials := map[string]any{"api_key": "synthetic-api-key", "base_url": "https://ac116.invalid"}
				if auth == service.AccountTypeOAuth {
					credentials = map[string]any{"access_token": "synthetic-oauth-token"}
				}
				account := service.Account{ID: 11601, Platform: service.PlatformOpenAI, Type: auth,
					Status: service.StatusActive, Schedulable: true, Concurrency: 1,
					Credentials: credentials, Extra: map[string]any{"openai_passthrough": true}}
				backup := account
				backup.ID, backup.Priority = 11602, 1
				var attempts []int64
				upstream := ac57VideoUpstream(func(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
					attempts = append(attempts, accountID)
					require.Equal(t, http.MethodPost, req.Method)
					require.Contains(t, req.URL.Path, "/responses")
					headers := make(http.Header)
					headers.Set("Content-Type", "application/json")
					headers.Set("Retry-After", "17")
					headers.Set("Authorization", "Bearer synthetic-reply")
					headers.Set("Set-Cookie", "private=synthetic-reply")
					headers.Set("WWW-Authenticate", "Bearer synthetic-challenge")
					return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(upstreamBody))}, nil
				})
				cfg := &config.Config{}
				cfg.Gateway.MaxAccountSwitches = 1
				billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
				t.Cleanup(billingCache.Stop)
				usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
				concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
					acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				})
				gateway := service.NewOpenAIGatewayService(
					&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account, backup}},
					usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
					service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
					nil, nil, nil, nil, nil, nil, nil,
				)
				handler := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
				group := &service.Group{ID: 11603, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1}
				user := &service.User{ID: 11604, Status: service.StatusActive, Concurrency: 1, Balance: 10}
				key := &service.APIKey{ID: 11605, UserID: user.ID, GroupID: &group.ID, Status: service.StatusActive, User: user, Group: group}
				router := gin.New()
				router.POST("/v1/responses", func(c *gin.Context) {
					c.Set(string(middleware.ContextKeyAPIKey), key)
					c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
					handler.Responses(c)
				})
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.2","stream":false,"instructions":"fixture instructions","input":"hello"}`))
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				router.ServeHTTP(rec, req)

				wantStatus, wantMessage := http.StatusBadRequest, "Upstream request failed"
				switch status {
				case http.StatusUnauthorized:
					wantStatus, wantMessage = http.StatusBadGateway, "Upstream authentication failed"
				case http.StatusForbidden:
					wantStatus, wantMessage = http.StatusBadGateway, "Upstream access denied"
				}
				require.Equal(t, []int64{account.ID}, attempts)
				require.Equal(t, wantStatus, rec.Code, rec.Body.String())
				require.JSONEq(t, `{"error":{"type":"upstream_error","message":"`+wantMessage+`"}}`, rec.Body.String())
				require.Equal(t, "17", rec.Header().Get("Retry-After"))
				require.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
				for _, header := range []string{"Authorization", "Set-Cookie", "WWW-Authenticate"} {
					require.Empty(t, rec.Header().Values(header))
				}
				require.Empty(t, usage.snapshot())
				_, billed := billing.snapshot()
				require.Zero(t, billed)
			})
		}
	}
}
