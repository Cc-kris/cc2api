package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V07-R52 / AC138: an OAuth Images server error before any downstream output
// fails over across accounts, and exhausting the pool emits exactly one clear
// client error instead of replaying the same account.
func TestOpenAIImages_ServerErrorFailsOverAndReturnsOneErrorWhenExhausted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		endpoint = "/v1/images/generations"
		sseError = "data: {\"type\":\"error\",\"error\":{\"type\":\"server_error\",\"code\":\"server_error\",\"message\":\"image backend unavailable\"}}\n\n"
	)

	var mu sync.Mutex
	var authorizations []string
	transport := ac150ImageTransport(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		authorizations = append(authorizations, r.Header.Get("Authorization"))
		mu.Unlock()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}, "X-Request-Id": {"req_img_failover"}},
			Body:       io.NopCloser(strings.NewReader(sseError)),
		}, nil
	})
	accounts := []service.Account{
		{
			ID: 9601, Name: "image-oauth-first-error", Platform: service.PlatformOpenAI,
			Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 0,
			Credentials: map[string]any{"access_token": "token-first"},
		},
		{
			ID: 9602, Name: "image-oauth-second-error", Platform: service.PlatformOpenAI,
			Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1, Priority: 1,
			Credentials: map[string]any{"access_token": "token-second"},
		},
	}
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 2
	usage := &openAIWSUsageHandlerUsageLogRepoStub{created: make(chan *service.UsageLog, 2)}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	gateway := service.NewOpenAIGatewayService(
		&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, &openAIWSInMemoryHTTPUpstream{client: &http.Client{Transport: transport}},
		&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
	)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(cache), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	h.maxAccountSwitches = 10

	groupID := int64(9603)
	key := &service.APIKey{
		ID: 9604, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true},
		User:  &service.User{ID: 9605, Status: service.StatusActive},
	}
	var handlerCtx *gin.Context
	router := gin.New()
	router.POST(endpoint, func(c *gin.Context) {
		handlerCtx = c
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID, Concurrency: 1})
		h.Images(c)
	})
	body := `{"model":"gpt-image-1","prompt":"draw a cat","response_format":"b64_json"}`
	request := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, request)

	mu.Lock()
	gotAuthorizations := append([]string(nil), authorizations...)
	mu.Unlock()
	require.Equal(t, []string{"Bearer token-first", "Bearer token-second"}, gotAuthorizations, "5xx must skip same-account replay and switch accounts")

	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.Equal(t, "upstream_error", gjson.Get(rec.Body.String(), "error.type").String())
	require.Equal(t, "Upstream service temporarily unavailable", gjson.Get(rec.Body.String(), "error.message").String())

	require.NotNil(t, handlerCtx)
	rawEvents, ok := handlerCtx.Get(service.OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := rawEvents.([]*service.OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 2)
	require.Equal(t, "failover", events[0].Kind)
	require.Equal(t, "failover", events[1].Kind)
}
