package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type grokVideoBindFailureRepo struct {
	*streamBillingUsageLogRepo
	binds int
}

func (r *grokVideoBindFailureRepo) CreateGrokVideoTaskWithBilling(context.Context, int64, int64, *int64, string, int64, service.GrokVideoBillingSnapshot) error {
	r.binds++
	return context.DeadlineExceeded
}

func (*grokVideoBindFailureRepo) GetGrokVideoTaskBinding(context.Context, int64, int64, *int64, string) (*service.GrokVideoTaskBinding, error) {
	return nil, service.ErrUsageLogNotFound
}

func (*grokVideoBindFailureRepo) ObserveGrokVideoTaskCompletion(context.Context, int64, int64, *int64, string, int64, time.Time) (time.Time, error) {
	panic("a task that failed to bind must not observe completion")
}

func TestGrokVideoCreate_BindFailureReturnsBadGatewayWithoutSuccessOrUsage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		path      = "/v1/videos/generations"
		model     = "grok-imagine-video"
		origin    = "https://video-forward-fixture.invalid"
		reply     = `{"request_id":"unstored-task","status":"pending"}`
		groupID   = int64(5800)
		keyID     = int64(5801)
		userID    = int64(5802)
		accountID = int64(5803)
	)
	gid := groupID
	accounts := &openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{{
		ID: accountID, Platform: service.PlatformGrok, Type: service.AccountTypeAPIKey,
		Status: service.StatusActive, Schedulable: true, Concurrency: 1, GroupIDs: []int64{gid}, Priority: 1,
		Credentials: map[string]any{"api_key": "fixture-video-key", "base_url": origin, "model_mapping": map[string]any{model: model}},
	}}}
	var dispatches int
	upstream := ac57VideoUpstream(func(req *http.Request, proxy string, account int64, _ int) (*http.Response, error) {
		dispatches++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	repo := &grokVideoBindFailureRepo{streamBillingUsageLogRepo: &streamBillingUsageLogRepo{}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	cache := &concurrencyCacheMock{
		acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
		acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
	}
	concurrency := service.NewConcurrencyService(cache)
	gateway := service.NewOpenAIGatewayService(accounts, repo, nil, nil, nil, nil, nil, cfg, nil, concurrency,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	h := NewOpenAIGatewayHandler(gateway, concurrency, billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	router := gin.New()
	router.POST(path, func(c *gin.Context) {
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: keyID, GroupID: &gid, Group: &service.Group{ID: gid, Platform: service.PlatformGrok, Status: service.StatusActive, AllowImageGeneration: true},
			User: &service.User{ID: userID, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: userID, Concurrency: 1})
		h.GrokVideoGeneration(c)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(`{"model":"`+model+`","prompt":"fixture","resolution":"720p","duration":6}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "Video request could not be stored safely")
	require.NotContains(t, rec.Body.String(), "unstored-task", "the upstream task id must not reach the client")
	require.Equal(t, 1, dispatches, "a bind failure must not re-dispatch the creation request")
	require.Equal(t, 1, repo.binds)
	require.Empty(t, repo.snapshot(), "a task that was not stored must not record usage")
}
