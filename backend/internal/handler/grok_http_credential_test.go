package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokTextCredentialRepo struct {
	openAIWSSilentRetryAccountRepoStub
	mutations []int64
}

func (r *grokTextCredentialRepo) SetGrokCredentialErrorIfMatch(_ context.Context, id int64, _ service.GrokCredentialMutationSnapshot, _ string) (bool, error) {
	r.mutations = append(r.mutations, id)
	return true, nil
}

func (*grokTextCredentialRepo) SetGrokCredentialTempUnschedulableIfMatch(context.Context, int64, service.GrokCredentialMutationSnapshot, time.Time, string) (bool, error) {
	panic("unexpected temporary mutation in credential fixture")
}

func TestGrokHTTPTextCredentialRouting(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range []struct {
		name, path, body string
		handle           func(*OpenAIGatewayHandler, *gin.Context)
	}{
		{"responses", "/v1/responses", `{"model":"grok-4.5","input":"hello"}`, (*OpenAIGatewayHandler).Responses},
		{"chat_bridge", "/v1/chat/completions", `{"model":"grok-4.5","messages":[{"role":"user","content":"hello"}]}`, (*OpenAIGatewayHandler).ChatCompletions},
		{"chat_raw", "/v1/chat/completions", `{"model":"grok-4.5","stop":["end"],"messages":[{"role":"user","content":"hello"}]}`, (*OpenAIGatewayHandler).ChatCompletions},
		{"messages", "/v1/messages", `{"model":"grok-4.5","max_tokens":8,"messages":[{"role":"user","content":"hello"}]}`, (*OpenAIGatewayHandler).Messages},
	} {
		for _, scenario := range []struct {
			name, reason string
			ids          []int64
		}{
			{"provider_stop", string(service.GrokCredentialReasonProviderConfig), []int64{1}},
			{"budget_stop", string(service.GrokCredentialReasonFailoverTimeout), []int64{1}},
			{"account_exhaustion", string(service.GrokCredentialReasonMissing), []int64{1, 2}},
			{"cancelled", "", []int64{1}},
		} {
			t.Run(route.name+"/"+scenario.name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				var selected []int64
				cache := &concurrencyCacheMock{
					acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
					acquireAccountSlotFn: func(_ context.Context, id int64, _ int, _ string) (bool, error) {
						selected = append(selected, id)
						if scenario.name == "cancelled" {
							cancel()
						}
						return true, nil
					},
				}
				repo := &grokTextCredentialRepo{}
				for _, id := range []int64{1, 2} {
					repo.accounts = append(repo.accounts, service.Account{
						ID: id, Priority: int(id), Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
						Status: service.StatusActive, Schedulable: true, Concurrency: 1,
					})
				}
				cfg := &config.Config{RunMode: config.RunModeSimple}
				cfg.Gateway.FailoverOnAnyError = true
				cfg.Gateway.FailoverSameAccountRetries = 2
				concurrency := service.NewConcurrencyService(cache)
				billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
				// Nil upstream is intentional: a credential-stage failure must not reach transport.
				gateway := service.NewOpenAIGatewayService(repo, nil, nil, nil, nil, nil, nil,
					cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billing, nil,
					&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
				if scenario.name != "provider_stop" {
					gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
				}
				h := &OpenAIGatewayHandler{gatewayService: gateway, billingCacheService: billing,
					apiKeyService: &service.APIKeyService{}, cfg: cfg, imageLimiter: &imageConcurrencyLimiter{},
					concurrencyHelper: NewConcurrencyHelper(concurrency, SSEPingFormatNone, time.Second),
				}
				recorder := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(recorder)
				c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, route.path, strings.NewReader(route.body))
				groupID := int64(1)
				c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
					ID: 2, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: service.PlatformGrok,
						AllowMessagesDispatch: true, FailoverOnAnyError: true}, User: &service.User{ID: 3, Status: service.StatusActive},
				})
				c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 3, Concurrency: 1})
				if scenario.name == "budget_stop" {
					c.Set("grok_credential_failover_deadline", time.Now().Add(-time.Second))
				}
				route.handle(h, c)
				require.Equal(t, scenario.ids, selected, recorder.Body.String())
				if scenario.reason == "" {
					require.Equal(t, statusClientClosedRequest, recorder.Code, recorder.Body.String())
					require.Empty(t, recorder.Body.String())
					_, logged := c.Get(service.OpsUpstreamErrorsKey)
					require.False(t, logged)
					return
				}
				require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
				require.Equal(t, service.GrokCredentialUnavailableClientMessage, gjson.Get(recorder.Body.String(), "error.message").String())
				if route.name == "messages" {
					require.Equal(t, "error", gjson.Get(recorder.Body.String(), "type").String())
				}
				require.NotContains(t, recorder.Body.String(), scenario.reason)
				rawEvents, ok := c.Get(service.OpsUpstreamErrorsKey)
				require.True(t, ok)
				events := rawEvents.([]*service.OpsUpstreamErrorEvent)
				require.Len(t, events, len(scenario.ids))
				for i, event := range events {
					require.Equal(t, scenario.ids[i], event.AccountID)
					require.Equal(t, string(service.GatewayFailureStageAccountAuth), event.Stage)
					require.Equal(t, scenario.reason, event.Reason)
					require.Zero(t, event.UpstreamStatusCode)
				}
				if scenario.name == "account_exhaustion" {
					require.Equal(t, scenario.ids, repo.mutations)
				} else {
					require.Empty(t, repo.mutations)
				}
			})
		}
	}
}

func TestGrokHTTPTextCredentialFailureAfterStreamStarted(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	for _, tc := range []struct {
		path, wantEvent string
		write           func(*gin.Context, *service.UpstreamFailoverError, bool)
	}{
		{"/v1/responses", "response.failed", h.handleFailoverExhausted},
		{"/v1/chat/completions", "event: error", h.handleFailoverExhausted},
		{"/v1/messages", "event: error", h.handleAnthropicFailoverExhausted},
	} {
		t.Run(tc.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
			c.Writer.WriteHeaderNow()
			service.AppendOpsUpstreamError(c, service.OpsUpstreamErrorEvent{Stage: "account_auth", Platform: service.PlatformGrok})
			tc.write(c, &service.UpstreamFailoverError{Stage: service.GatewayFailureStageAccountAuth}, true)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Contains(t, recorder.Body.String(), tc.wantEvent)
			require.Contains(t, recorder.Body.String(), service.GrokCredentialUnavailableClientMessage)
			streamErr, ok := service.GetOpsStreamError(c)
			require.True(t, ok)
			require.Equal(t, http.StatusServiceUnavailable, streamErr.IntendedStatus)
			require.Len(t, streamErr.UpstreamErrors, 1)
		})
	}
}
