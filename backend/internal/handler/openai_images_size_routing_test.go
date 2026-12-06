package handler

import (
	"context"
	"fmt"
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

// TestOpenAIImages_SizeTierUnsupportedReturns400 covers V07-AC06: when the only
// candidate account is limited to 1K and the request asks for 4K, the gateway
// must answer 400 invalid_request_error naming the tier instead of dispatching
// upstream or falling back to 503.
func TestOpenAIImages_SizeTierUnsupportedReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const endpoint = "/v1/images/generations"

	dispatches := 0
	transport := ac150ImageTransport(func(r *http.Request) (*http.Response, error) {
		dispatches++
		return nil, fmt.Errorf("unexpected upstream dispatch to %s", r.URL)
	})

	accounts := []service.Account{{
		ID: 9151, Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1,
		Credentials: map[string]any{"access_token": "fixture-size-tier"},
		Extra:       map[string]any{service.AccountExtraOpenAIImageSizeTiers: []any{"1K"}},
		GroupIDs:    []int64{9152},
	}}
	cfg := &config.Config{}
	cfg.RunMode = config.RunModeSimple
	cfg.Default.RateMultiplier = 1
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

	groupID := int64(9152)
	key := &service.APIKey{
		ID: 9153, GroupID: &groupID,
		Group: &service.Group{ID: groupID, Platform: service.PlatformOpenAI, Status: service.StatusActive, AllowImageGeneration: true},
		User:  &service.User{ID: 9154, Status: service.StatusActive},
	}
	router := gin.New()
	router.POST(endpoint, func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), key)
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: key.User.ID})
		h.Images(c)
	})

	body := `{"model":"gpt-image-1","prompt":"a synthetic 4K picture","size":"3840x2160"}`
	request := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, request)

	require.Zero(t, dispatches, "an unsupported size tier must not reach upstream")
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Equal(t, "invalid_request_error", gjson.GetBytes(rec.Body.Bytes(), "error.type").String(), rec.Body.String())
	require.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").String(), "4K", rec.Body.String())
	require.Empty(t, usage.created, "a rejected size tier is not billable")
}
