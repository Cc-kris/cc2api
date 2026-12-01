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
	grokBridgeUsageFailoverModel = "grok-4.5"
	grokBridgeUsageFailoverHost  = "grok-bridge-usage-fixture.invalid"
	grokBridgeUsageFailoverCache = "v06-t22-bridge-cache"
)

// grokBridgeUsageFailoverUpstream serves a synthetic xAI Responses stream for
// the bridged Chat path. Detail-only usage must fail over before any client
// byte is written. The request carries no tools.
type grokBridgeUsageFailoverUpstream struct {
	t         *testing.T
	validID   int64
	idleID    int64
	wireModel string
	calls     []int64
	request   *gin.Context
}

func (u *grokBridgeUsageFailoverUpstream) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.t.Helper()
	u.calls = append(u.calls, id)
	require.False(u.t, u.request.Writer.Written(), "detail-only usage must not commit the client response before failover")
	require.Empty(u.t, proxy)
	require.Equal(u.t, http.MethodPost, req.Method)
	require.Equal(u.t, "https://"+grokBridgeUsageFailoverHost+"/v1/responses", req.URL.String())
	require.Equal(u.t, "Bearer fixture-"+strconv.FormatInt(id, 10), req.Header.Get("Authorization"))
	body, err := io.ReadAll(req.Body)
	require.NoError(u.t, err)
	require.NoError(u.t, req.Body.Close())
	require.Equal(u.t, u.wireModel, gjson.GetBytes(body, "model").String())
	require.True(u.t, gjson.GetBytes(body, "stream").Bool())
	require.False(u.t, gjson.GetBytes(body, "tools").Exists(), "fixture must not declare tools")

	if id == u.idleID {
		reader, writer := io.Pipe()
		u.t.Cleanup(func() { _ = writer.Close() })
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: reader}, nil
	}

	var response string
	if id == u.validID {
		response = fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_good_%d\",\"model\":%q}}\n\n"+
			"data: {\"type\":\"response.output_text.delta\",\"delta\":\"success-text\"}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_good_%d\",\"model\":%q,\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"success-text\"}]}],\"usage\":{\"input_tokens\":12,\"output_tokens\":3}}}\n\n",
			id, u.wireModel, id, u.wireModel)
	} else {
		response = fmt.Sprintf("data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_detail_%d\",\"model\":%q}}\n\n"+
			"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_detail_%d\",\"model\":%q,\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"detail-only-%d\"}]}],\"usage\":{\"input_tokens_details\":{\"image_tokens\":99}}}}\n\n",
			id, u.wireModel, id, u.wireModel, id)
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(response + "data: [DONE]\n\n"))}, nil
}

func (u *grokBridgeUsageFailoverUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestGrokBridgedChatDetailOnlyUsageFailsOverBeforeCommit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const firstID, secondID = 54701, 54702
	for _, tc := range []struct {
		name       string
		validID    int64
		idleID     int64
		compatible bool
		nonGrok    bool
	}{
		{name: "second account aggregate usage completes", validID: secondID},
		{name: "first account idles with retries configured", idleID: firstID, validID: secondID},
		{name: "both accounts detail only fail closed"},
		{name: "compatible mapped alias fails over", validID: secondID, compatible: true},
		{name: "compatible mapped alias fails closed", compatible: true},
		{name: "non Grok detail only completes without failover", compatible: true, nonGrok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 1
			if tc.idleID != 0 {
				cfg.Gateway.StreamDataIntervalTimeout = 1
				cfg.Gateway.FailoverOnAnyError = true
				cfg.Gateway.FailoverSameAccountRetries = 3
			}
			platform, accountType := service.PlatformGrok, service.AccountTypeOAuth
			clientModel, wireModel := grokBridgeUsageFailoverModel, grokBridgeUsageFailoverModel
			if tc.compatible {
				platform, accountType = service.PlatformOpenAI, service.AccountTypeAPIKey
				clientModel, wireModel = "vendor/grok-4.5", "private-alias"
			}
			if tc.nonGrok {
				clientModel, wireModel = "vendor/gpt-5.4", "private-gpt-alias"
			}
			group := &service.Group{ID: 54700, Platform: platform, Status: service.StatusActive}
			accounts := make([]service.Account, 0, 2)
			for priority, id := range []int64{firstID, secondID} {
				token := "fixture-" + strconv.FormatInt(id, 10)
				credentials := map[string]any{"base_url": "https://" + grokBridgeUsageFailoverHost}
				if tc.compatible {
					credentials["api_key"] = token
					credentials["model_mapping"] = map[string]any{clientModel: wireModel}
				} else {
					credentials["access_token"] = token
					credentials["refresh_token"] = "fixture-refresh"
					credentials["expires_at"] = time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
				}
				if id == tc.idleID {
					credentials["pool_mode"] = true
					credentials["pool_mode_retry_count"] = 3
				}
				accounts = append(accounts, service.Account{
					ID: id, GroupIDs: []int64{group.ID}, Platform: platform, Type: accountType,
					Status: service.StatusActive, Schedulable: true, Priority: priority, Concurrency: 1,
					Credentials: credentials,
				})
			}
			usage := &streamBillingUsageLogRepo{}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			body := fmt.Sprintf(`{"model":%q,"stream":%t,"prompt_cache_key":%q,"messages":[{"role":"user","content":"hello"}]}`, clientModel, !tc.nonGrok, grokBridgeUsageFailoverCache)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			apiKey := &service.APIKey{
				ID: 54703, GroupID: &group.ID, Group: group, User: &service.User{ID: 54704, Status: service.StatusActive},
			}
			c.Set("api_key", apiKey)
			c.Set(string(middleware.ContextKeyAPIKey), apiKey)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 54704})
			upstream := &grokBridgeUsageFailoverUpstream{t: t, validID: tc.validID, idleID: tc.idleID, wireModel: wireModel, request: c}
			svc := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream, &service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil,
			)
			svc.SetGrokTokenProvider(service.NewGrokTokenProvider(&openAIWSSilentRetryAccountRepoStub{accounts: accounts}, nil))
			h := NewOpenAIGatewayHandler(svc, service.NewConcurrencyService(nil), billing, service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg), nil, nil, nil, cfg)
			h.ChatCompletions(c)

			if tc.nonGrok {
				require.Equal(t, []int64{firstID}, upstream.calls)
				require.Equal(t, http.StatusOK, rec.Code)
				require.Equal(t, "detail-only-"+strconv.Itoa(firstID), gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.content").String())
				return
			}
			require.Equal(t, []int64{firstID, secondID}, upstream.calls)
			require.NotContains(t, rec.Body.String(), "detail-only-")
			if tc.validID == 0 {
				require.Equal(t, http.StatusBadGateway, rec.Code)
				require.Equal(t, "grok_missing_usage", gjson.GetBytes(rec.Body.Bytes(), "error.code").String())
				require.NotContains(t, rec.Body.String(), "[DONE]")
				require.Empty(t, usage.snapshot())
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			require.Equal(t, 1, strings.Count(rec.Body.String(), "success-text"))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "data: [DONE]"))
			logs := usage.snapshot()
			require.Len(t, logs, 1)
			require.Equal(t, tc.validID, logs[0].AccountID)
			require.Equal(t, 12, logs[0].InputTokens)
			require.Equal(t, 3, logs[0].OutputTokens)
		})
	}
}
