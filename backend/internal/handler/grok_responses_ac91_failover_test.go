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
	"github.com/tidwall/gjson"
)

type ac91GrokAccountRepo struct {
	openAIWSSilentRetryAccountRepoStub
	cooldowns []int64
}

func (r *ac91GrokAccountRepo) SetTempUnschedulable(_ context.Context, id int64, _ time.Time, _ string) error {
	r.cooldowns = append(r.cooldowns, id)
	return nil
}

func TestGrokResponsesAC91MethodRejectionSwitchesForOneRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const firstID, secondID int64 = 91001, 91002
	const origin = "https://grok-ac91-fixture.invalid"
	const path = "/v1/responses"
	group := &service.Group{ID: 91000, Platform: service.PlatformGrok, Status: service.StatusActive}
	repo := &ac91GrokAccountRepo{}
	for priority, id := range []int64{firstID, secondID} {
		repo.accounts = append(repo.accounts, service.Account{
			ID: id, GroupIDs: []int64{group.ID}, Priority: priority, Platform: service.PlatformGrok,
			Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
			Credentials: map[string]any{
				"base_url": origin, "access_token": "fixture-ac91-" + strconv.FormatInt(id, 10),
				"refresh_token": "fixture-ac91-unused", "expires_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339),
			},
		})
	}

	cfg := &config.Config{RunMode: config.RunModeSimple}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxAccountSwitches = 1
	billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(billing.Stop)
	usage := &streamBillingUsageLogRepo{}
	var calls []int64
	var active *gin.Context
	upstream := ac57VideoUpstream(func(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
		require.False(t, active.Writer.Written(), "no response should be committed before either account replies")
		calls = append(calls, id)
		require.Empty(t, proxy)
		require.Equal(t, http.MethodPost, req.Method)
		require.Equal(t, origin+path, req.URL.String())
		require.Equal(t, "Bearer fixture-ac91-"+strconv.FormatInt(id, 10), req.Header.Get("Authorization"))
		body, err := io.ReadAll(req.Body)
		require.NoError(t, err)
		require.NoError(t, req.Body.Close())
		require.Equal(t, "grok-4.5", gjson.GetBytes(body, "model").String())
		require.NotEmpty(t, gjson.GetBytes(body, "input").String())
		status := http.StatusOK
		payload := fmt.Sprintf(`{"id":"resp_ac91_%d","object":"response","status":"completed","model":"grok-4.5","output":[],"usage":{"input_tokens":7,"output_tokens":2}}`, id)
		if len(calls) == 1 {
			status = http.StatusMethodNotAllowed
			payload = `{"error":{"message":"fixture-only method failure"}}`
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}, nil
	})
	gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
		service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
	gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
	h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing, &service.APIKeyService{}, nil, nil, nil, cfg)
	callResponses := func(input string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(fmt.Sprintf(`{"model":"grok-4.5","input":%q}`, input)))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
			ID: 91003, GroupID: &group.ID, Group: group, User: &service.User{ID: 91004, Status: service.StatusActive},
		})
		c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 91004})
		active = c
		h.Responses(c)
		return rec
	}

	recovered := callResponses("first request")
	require.Equal(t, []int64{firstID, secondID}, calls)
	require.Equal(t, http.StatusOK, recovered.Code, recovered.Body.String())
	require.Equal(t, "resp_ac91_91002", gjson.Get(recovered.Body.String(), "id").String())
	require.NotContains(t, recovered.Body.String(), "fixture-only method failure")
	logs := usage.snapshot()
	require.Len(t, logs, 1)
	require.Equal(t, secondID, logs[0].AccountID)
	require.Equal(t, 7, logs[0].InputTokens)
	require.Equal(t, 2, logs[0].OutputTokens)

	fresh := callResponses("independent request")
	require.Equal(t, []int64{firstID, secondID, firstID}, calls, "method rejection must not block the account on another request")
	require.Equal(t, http.StatusOK, fresh.Code, fresh.Body.String())
	require.Equal(t, "resp_ac91_91001", gjson.Get(fresh.Body.String(), "id").String())
	require.Empty(t, repo.cooldowns)
	logs = usage.snapshot()
	require.Len(t, logs, 2)
	require.Equal(t, firstID, logs[1].AccountID)
}
