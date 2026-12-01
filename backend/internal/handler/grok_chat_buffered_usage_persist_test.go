package handler

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const (
	grokBufferedUsageModel = "grok-4.5"
	grokBufferedUsageHost  = "grok-buffered-usage-fixture.invalid"
)

// grokBufferedUsageUpstream serves a synthetic xAI Responses SSE stream for a
// non-streaming client Chat request. The bridge always reads upstream SSE, so
// the buffered path consumes the same fixture shape as the streaming path.
type grokBufferedUsageUpstream struct {
	t       *testing.T
	validID int64
	calls   []int64
}

func (u *grokBufferedUsageUpstream) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.t.Helper()
	u.calls = append(u.calls, id)
	require.Empty(u.t, proxy)
	require.Equal(u.t, http.MethodPost, req.Method)
	require.Equal(u.t, "https://"+grokBufferedUsageHost+"/v1/responses", req.URL.String())
	require.Equal(u.t, "Bearer fixture-"+strconv.FormatInt(id, 10), req.Header.Get("Authorization"))
	body, err := io.ReadAll(req.Body)
	require.NoError(u.t, err)
	require.NoError(u.t, req.Body.Close())
	require.Equal(u.t, grokBufferedUsageModel, gjson.GetBytes(body, "model").String())

	var response string
	if id == u.validID {
		response = fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_good_%d\",\"model\":%q}}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_good_%d\",\"model\":%q,\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"buffered-success\"}]}],\"usage\":{\"input_tokens\":12,\"output_tokens\":3}}}\n\n",
			id, grokBufferedUsageModel, id, grokBufferedUsageModel)
	} else {
		response = fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_detail_%d\",\"model\":%q}}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_detail_%d\",\"model\":%q,\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"buffered-detail-only\"}]}],\"usage\":{\"input_tokens_details\":{\"image_tokens\":99}}}}\n\n",
			id, grokBufferedUsageModel, id, grokBufferedUsageModel)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response + "data: [DONE]\n\n"))}, nil
}

func (u *grokBufferedUsageUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestGrokChatBufferedDetailOnlyUsagePersistsOnlyBillableAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const firstID, secondID = 54801, 54802
	for _, tc := range []struct {
		name    string
		validID int64
	}{
		{name: "second account aggregate usage persists once", validID: secondID},
		{name: "both accounts detail only persist nothing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 1
			group := &service.Group{ID: 54800, Platform: service.PlatformGrok, Status: service.StatusActive}
			accounts := make([]service.Account, 0, 2)
			for priority, id := range []int64{firstID, secondID} {
				accounts = append(accounts, service.Account{
					ID: id, GroupIDs: []int64{group.ID}, Platform: service.PlatformGrok, Type: service.AccountTypeOAuth,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
					Credentials: map[string]any{
						"access_token":  "fixture-" + strconv.FormatInt(id, 10),
						"refresh_token": "fixture-refresh",
						"expires_at":    time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339),
						"base_url":      "https://" + grokBufferedUsageHost,
					},
				})
			}
			usage := &streamBillingUsageLogRepo{}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"`+grokBufferedUsageModel+`","stream":false,"messages":[{"role":"user","content":"hello"}]}`))
			c.Request.Header.Set("Content-Type", "application/json")
			apiKey := &service.APIKey{
				ID: 54803, GroupID: &group.ID, Group: group, User: &service.User{ID: 54804, Status: service.StatusActive},
			}
			c.Set("api_key", apiKey)
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 54804})
			upstream := &grokBufferedUsageUpstream{t: t, validID: tc.validID}
			svc := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			svc.SetGrokTokenProvider(service.NewGrokTokenProvider(&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, nil))
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
			h.ChatCompletions(c)

			require.Equal(t, []int64{firstID, secondID}, upstream.calls)
			require.NotContains(t, rec.Body.String(), "buffered-detail-only")
			if tc.validID == 0 {
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.Equal(t, "grok_missing_usage", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
				require.Empty(t, usage.snapshot())
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, "buffered-success", gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String())
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, tc.validID, logs[0].AccountID)
			require.Equal(t, 12, logs[0].InputTokens)
			require.Equal(t, 3, logs[0].OutputTokens)
		})
	}
}
