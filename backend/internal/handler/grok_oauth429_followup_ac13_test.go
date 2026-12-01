package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// ac13GrokAccountRepo adds the UpdateExtra write that the 429 usage snapshot
// path calls; the ac91 fixture never reached that write, so it lacked it.
type ac13GrokAccountRepo struct {
	ac91GrokAccountRepo
}

func (r *ac13GrokAccountRepo) UpdateExtra(_ context.Context, _ int64, _ map[string]any) error {
	return nil
}

// SetRateLimited is reached on the 429 path via persistGrokRateLimit.
func (r *ac13GrokAccountRepo) SetRateLimited(_ context.Context, _ int64, _ time.Time) error {
	return nil
}

// AC13 follow-up gate: first Grok OAuth 429 arms exactly one different-account
// follow-up; a 500 on that follow-up stops the request even when more OAuth
// accounts remain schedulable. Synthetic fixtures only; no network.
func TestGrokResponsesAC13OAuth429ThenFollowup500StopsWithoutThirdAccount(t *testing.T) {
	t.Run("normal", func(t *testing.T) { testGrokResponsesAC13OAuth429Followup(t, false) })
	t.Run("any error failover with same-account retries", func(t *testing.T) { testGrokResponsesAC13OAuth429Followup(t, true) })
}

func testGrokResponsesAC13OAuth429Followup(t *testing.T, anyError bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	const firstID, secondID, thirdID int64 = 13001, 13002, 13003
	const origin = "https://grok-ac13-fixture.invalid"
	const path = "/v1/responses"
	group := &service.Group{ID: 13000, Platform: service.PlatformGrok, Status: service.StatusActive, FailoverOnAnyError: anyError}
	repo := &ac13GrokAccountRepo{}
	for priority, id := range []int64{firstID, secondID, thirdID} {
		repo.accounts = append(repo.accounts, service.Account{
			ID: id, GroupIDs: []int64{group.ID}, Priority: priority, Platform: service.PlatformGrok,
			Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{
				"base_url": origin, "access_token": "fixture-ac13-" + strconv.FormatInt(id, 10),
				"refresh_token": "fixture-ac13-unused", "expires_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339),
			},
		})
	}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 3
	cfg.Gateway.FailoverOnAnyError = anyError
	cfg.Gateway.FailoverSameAccountRetries = 2
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	usage := &streamBillingUsageLogRepo{}
	var calls []int64
	var active *gin.Context
	upstream := ac57VideoUpstream(func(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
		require.False(t, active.Writer.Written(), "no response may be committed while follow-up is pending")
		calls = append(calls, id)
		require.Empty(t, proxy)
		require.Equal(t, origin+path, req.URL.String())
		require.Equal(t, "Bearer fixture-ac13-"+strconv.FormatInt(id, 10), req.Header.Get("Authorization"))
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.NoError(t, req.Body.Close())
		require.NotEmpty(t, body)
		status := http.StatusOK
		payload := fmt.Sprintf(`{"id":"resp_ac13_%d","object":"response","status":"completed","model":"grok-4.5","output":[],"usage":{"input_tokens":7,"output_tokens":2}}`, id)
		switch id {
		case firstID:
			status = http.StatusTooManyRequests
			payload = `{"error":{"message":"fixture-only oauth 429"}}`
		case secondID:
			status = http.StatusInternalServerError
			payload = `{"error":{"message":"fixture-only followup 500"}}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader(`{"model":"grok-4.5","input":"ac13 follow-up"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
		ID: 13003, GroupID: &group.ID, Group: group, User: &service.User{ID: 13004, Status: service.StatusActive},
	})
	c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 13004})
	active = c
	h.Responses(c)

	require.Equal(t, []int64{firstID, secondID}, calls, "exactly one follow-up account; third account must not be tried")
	require.Equal(t, http.StatusBadGateway, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "Upstream service temporarily unavailable")
	require.NotContains(t, rec.Body.String(), "resp_ac13_")
	require.Empty(t, usage.snapshot(), "failed attempts must not write usage")
}
