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

type grokMediaCredentialBindingRepo struct {
	service.UsageLogRepository
}

func (grokMediaCredentialBindingRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*service.GrokVideoTaskBinding, error) {
	return &service.GrokVideoTaskBinding{AccountID: 2}, nil
}

func (grokMediaCredentialBindingRepo) CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot) error {
	panic("credential failure must not create a video binding")
}

func (grokMediaCredentialBindingRepo) ObserveGrokVideoTaskCompletion(context.Context, int64, int64, *int64, string, int64, time.Time) (time.Time, error) {
	panic("credential failure must not observe video completion")
}

func TestGrokMediaCredentialRouting(t *testing.T) {
	for _, tc := range []struct {
		name         string
		endpoint     service.GrokMediaEndpoint
		reason       service.GatewayFailureReason
		selected     []int64
		mutations    []int64
		accountCount int64
	}{
		{"provider stops create", service.GrokMediaEndpointVideosGenerations, service.GrokCredentialReasonProviderConfig, []int64{1}, nil, 3},
		{"request budget stops create", service.GrokMediaEndpointVideosGenerations, service.GrokCredentialReasonFailoverTimeout, []int64{1}, nil, 3},
		{"create switches only up to its cap", service.GrokMediaEndpointVideosGenerations, service.GrokCredentialReasonMissing, []int64{1, 2}, []int64{1, 2}, 3},
		{"create with no alternate", service.GrokMediaEndpointVideosGenerations, service.GrokCredentialReasonMissing, []int64{1}, []int64{1}, 1},
		{"status stays with its owner", service.GrokMediaEndpointVideoStatus, service.GrokCredentialReasonMissing, []int64{2}, []int64{2}, 3},
		{"content stays with its owner", service.GrokMediaEndpointVideoContent, service.GrokCredentialReasonMissing, []int64{2}, []int64{2}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var selected []int64
			cache := &concurrencyCacheMock{
				acquireUserSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(_ context.Context, id int64, _ int, _ string) (bool, error) {
					selected = append(selected, id)
					return true, nil
				},
			}
			repo := &grokTextCredentialRepo{}
			groupID := int64(1)
			for id := int64(1); id <= tc.accountCount; id++ {
				repo.accounts = append(repo.accounts, service.Account{
					ID: id, Priority: int(id), Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
					Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{groupID},
					Extra: map[string]any{service.GrokMediaEligibleExtraKey: true},
				})
			}
			cfg := &config.Config{RunMode: config.RunModeSimple}
			// Broad failover substitutes its own safety cap for the ordinary cap.
			cfg.Gateway.FailoverOnAnyError = tc.name != "create switches only up to its cap"
			cfg.Gateway.FailoverSameAccountRetries = 2
			concurrency := service.NewConcurrencyService(cache)
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			// No upstream transport: credential-stage failures stop before inference.
			gateway := service.NewOpenAIGatewayService(repo, grokMediaCredentialBindingRepo{}, nil, nil, nil, nil, nil,
				cfg, nil, concurrency, service.NewBillingService(cfg, nil), nil, billing, nil,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			if tc.reason != service.GrokCredentialReasonProviderConfig {
				gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
			}
			h := &OpenAIGatewayHandler{gatewayService: gateway, billingCacheService: billing,
				apiKeyService: &service.APIKeyService{}, cfg: cfg, imageLimiter: &imageConcurrencyLimiter{}, maxAccountSwitches: 1,
				concurrencyHelper: NewConcurrencyHelper(concurrency, SSEPingFormatNone, time.Second),
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			taskID := "task-fixture"
			switch tc.endpoint {
			case service.GrokMediaEndpointVideoStatus:
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+taskID, nil)
			case service.GrokMediaEndpointVideoContent:
				c.Request = httptest.NewRequest(http.MethodGet, "/v1/videos/"+taskID+"/content", nil)
			default:
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos/generations", strings.NewReader(`{"model":"grok-imagine-video","prompt":"fixture"}`))
				c.Request.Header.Set("Content-Type", "application/json")
			}
			c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
				ID: 2, GroupID: &groupID, Group: &service.Group{ID: groupID, Platform: service.PlatformGrok,
					AllowImageGeneration: true, FailoverOnAnyError: true}, User: &service.User{ID: 3, Status: service.StatusActive},
			})
			c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 3, Concurrency: 1})
			if tc.reason == service.GrokCredentialReasonFailoverTimeout {
				c.Set("grok_credential_failover_deadline", time.Now().Add(-time.Second))
			}
			h.handleGrokMedia(c, tc.endpoint, taskID)
			require.Equal(t, tc.selected, selected, recorder.Body.String())
			require.Equal(t, tc.mutations, repo.mutations)
			require.Equal(t, http.StatusServiceUnavailable, recorder.Code, recorder.Body.String())
			require.Equal(t, "upstream_error", gjson.Get(recorder.Body.String(), "error.type").String())
			require.Equal(t, service.GrokCredentialUnavailableClientMessage, gjson.Get(recorder.Body.String(), "error.message").String())
			require.NotContains(t, recorder.Body.String(), string(tc.reason))
			rawEvents, ok := c.Get(service.OpsUpstreamErrorsKey)
			require.True(t, ok)
			events := rawEvents.([]*service.OpsUpstreamErrorEvent)
			require.Len(t, events, len(tc.selected))
			for i, event := range events {
				require.Equal(t, tc.selected[i], event.AccountID)
				require.Equal(t, string(tc.reason), event.Reason)
				require.Zero(t, event.UpstreamStatusCode)
			}
		})
	}
}

func TestGrokMediaCredentialFailureDoesNotWriteAfterCancelOrCommit(t *testing.T) {
	h := &OpenAIGatewayHandler{}
	failure := &service.UpstreamFailoverError{Stage: service.GatewayFailureStageAccountAuth}
	for _, committed := range []bool{false, true} {
		recorder := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(recorder)
		ctx, cancel := context.WithCancel(context.Background())
		c.Request = httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/videos/task-fixture/content", nil)
		if committed {
			_, err := c.Writer.WriteString("already delivered")
			require.NoError(t, err)
		} else {
			cancel()
		}
		h.finishGrokMediaFailover(c, failure, false)
		cancel()
		if committed {
			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, "already delivered", recorder.Body.String())
			opsError, ok := service.GetOpsStreamError(c)
			require.True(t, ok)
			require.Equal(t, http.StatusServiceUnavailable, opsError.IntendedStatus)
		} else {
			require.False(t, c.Writer.Written())
			require.Empty(t, recorder.Body.String())
		}
	}
}
