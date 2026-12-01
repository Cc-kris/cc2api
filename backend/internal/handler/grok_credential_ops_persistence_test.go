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
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type grokCredentialOpsRoute struct {
	path, request, response, responseID, inputField string
	handle                                          func(*OpenAIGatewayHandler, *gin.Context)
}

// grokCredentialOpsTransport is sealed: it records only the successful
// substitute account's inference request and has no network fallback.
type grokCredentialOpsTransport struct {
	t                   *testing.T
	route               grokCredentialOpsRoute
	calls               []int64
	responseContentType string
}

func (u *grokCredentialOpsTransport) Do(req *http.Request, proxy string, id int64, _ int) (*http.Response, error) {
	u.t.Helper()
	u.calls = append(u.calls, id)
	require.Empty(u.t, proxy)
	require.Equal(u.t, http.MethodPost, req.Method)
	require.Equal(u.t, "https://credential-ops.invalid"+u.route.path, req.URL.String())
	require.True(u.t, req.Header.Get("Authorization") == "Bearer fixture-ops-access", "the fallback must use only the substitute credential")
	body, err := io.ReadAll(req.Body)
	require.NoError(u.t, err)
	require.NoError(u.t, req.Body.Close())
	require.Equal(u.t, "grok-4.5", gjson.GetBytes(body, "model").String())
	require.Equal(u.t, "hello", gjson.GetBytes(body, u.route.inputField).String())
	contentType := u.responseContentType
	if contentType == "" {
		contentType = "application/json"
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {contentType}},
		Body:       io.NopCloser(strings.NewReader(u.route.response)),
	}, nil
}

func (u *grokCredentialOpsTransport) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

func TestGrokResponsesCredentialAttemptsReachOpsRepository(t *testing.T) {
	testGrokCredentialAttemptsReachOpsRepository(t, grokResponsesCredentialOpsRoute())
}

func grokResponsesCredentialOpsRoute() grokCredentialOpsRoute {
	return grokCredentialOpsRoute{
		path:       "/v1/responses",
		request:    `{"model":"grok-4.5","input":"hello"}`,
		response:   `{"id":"resp_ops_recovered","object":"response","model":"grok-4.5","status":"completed","output":[],"usage":{"input_tokens":2,"output_tokens":1}}`,
		responseID: "resp_ops_recovered",
		inputField: "input",
		handle:     (*OpenAIGatewayHandler).Responses,
	}
}

func TestGrokRawChatCredentialAttemptsReachOpsRepository(t *testing.T) {
	testGrokCredentialAttemptsReachOpsRepository(t, grokRawChatCredentialOpsRoute())
}

func grokRawChatCredentialOpsRoute() grokCredentialOpsRoute {
	return grokCredentialOpsRoute{
		path: "/v1/chat/completions",
		// A non-null stop field selects the raw path, not the Responses bridge.
		request:    `{"model":"grok-4.5","stop":["end"],"messages":[{"role":"user","content":"hello"}]}`,
		response:   `{"id":"chat_ops_recovered","object":"chat.completion","model":"grok-4.5","choices":[{"index":0,"message":{"role":"assistant","content":"raw chat recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`,
		responseID: "chat_ops_recovered",
		inputField: "messages.0.content",
		handle:     (*OpenAIGatewayHandler).ChatCompletions,
	}
}

func grokCredentialOpsFixtureCredentials() map[string]any {
	return map[string]any{
		"access_token": "fixture-ops-access", "refresh_token": "fixture-ops-refresh",
		"expires_at": time.Now().Add(24 * time.Hour).Format(time.RFC3339), "base_url": "https://credential-ops.invalid",
	}
}

func testGrokCredentialAttemptsReachOpsRepository(t *testing.T, route grokCredentialOpsRoute) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	const firstID, secondID int64 = 75001, 75002
	for _, tc := range []struct {
		name   string
		status int
		failed []int64
	}{
		{name: "recovered", status: http.StatusOK, failed: []int64{firstID}},
		{name: "terminal", status: http.StatusServiceUnavailable, failed: []int64{firstID, secondID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetOpsErrorLoggerStateForTest(t)
			t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })
			captured := make(chan *service.OpsInsertErrorLogInput, 4)
			ops := service.NewOpsService(&opsErrorLoggerRepoStub{
				insertErrorLogFn: func(_ context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
					captured <- input
					return 1, nil
				},
			}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

			cfg := &config.Config{RunMode: config.RunModeSimple}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 1
			group := &service.Group{ID: 75000, Platform: service.PlatformGrok, Status: service.StatusActive}
			repo := &grokTextCredentialRepo{}
			for priority, id := range []int64{firstID, secondID} {
				repo.accounts = append(repo.accounts, service.Account{
					ID: id, GroupIDs: []int64{group.ID}, Priority: priority, Platform: service.PlatformGrok,
					Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				})
			}
			if tc.status == http.StatusOK {
				repo.accounts[1].Credentials = grokCredentialOpsFixtureCredentials()
			}
			upstream := &grokCredentialOpsTransport{t: t, route: route}
			usage := &streamBillingUsageLogRepo{}
			billing := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, cfg, nil)
			t.Cleanup(billing.Stop)
			gateway := service.NewOpenAIGatewayService(repo, usage, nil, nil, nil, nil, nil, cfg, nil, nil,
				service.NewBillingService(cfg, nil), nil, billing, upstream,
				&service.DeferredService{}, nil, nil, nil, nil, nil, nil, nil)
			gateway.SetGrokTokenProvider(service.NewGrokTokenProvider(repo, nil))
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), billing,
				&service.APIKeyService{}, nil, nil, nil, cfg)
			router := gin.New()
			router.Use(OpsErrorLoggerMiddleware(ops))
			router.POST(route.path, func(c *gin.Context) {
				c.Header("X-Request-Id", "fixture-credential-ops")
				c.Set(string(middleware.ContextKeyAPIKey), &service.APIKey{
					ID: 75003, GroupID: &group.ID, Group: group, User: &service.User{ID: 75004, Status: service.StatusActive},
				})
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: 75004})
				route.handle(h, c)
			})
			req := httptest.NewRequest(http.MethodPost, route.path, strings.NewReader(route.request))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			// Drain the actual logger worker before inspecting its repository input.
			require.True(t, StopOpsErrorLogWorkers())
			require.Len(t, captured, 1)
			entry := <-captured
			attemptsJSON := ""
			if entry.UpstreamErrorsJSON != nil {
				attemptsJSON = *entry.UpstreamErrorsJSON
			}
			require.Equal(t, tc.status, rec.Code, "%s (attempts=%s, writes=%v)", rec.Body.String(), attemptsJSON, repo.mutations)
			require.Equal(t, tc.failed, repo.mutations)
			if tc.status == http.StatusOK {
				require.Equal(t, []int64{secondID}, upstream.calls)
				require.Equal(t, route.responseID, gjson.Get(rec.Body.String(), "id").String())
				logs := usage.snapshot()
				require.Len(t, logs, 1)
				require.Equal(t, secondID, logs[0].AccountID)
				if route.path == "/v1/chat/completions" {
					require.Equal(t, "raw chat recovered", gjson.Get(rec.Body.String(), "choices.0.message.content").String())
					require.Equal(t, 2, logs[0].InputTokens)
					require.Equal(t, 1, logs[0].OutputTokens)
				}
			} else {
				require.Empty(t, upstream.calls)
				require.Empty(t, usage.snapshot())
				require.Equal(t, service.GrokCredentialUnavailableClientMessage, gjson.Get(rec.Body.String(), "error.message").String())
				require.NotContains(t, rec.Body.String(), string(service.GrokCredentialReasonMissing))
			}

			require.Equal(t, tc.status, entry.StatusCode)
			require.Equal(t, service.PlatformGrok, entry.Platform)
			require.Equal(t, route.path, entry.RequestPath)
			require.Equal(t, "fixture-credential-ops", entry.RequestID)
			require.Equal(t, string(service.GatewayFailureStageAccountAuth), entry.ErrorPhase)
			require.Equal(t, "provider", entry.ErrorOwner)
			require.Equal(t, "gateway", entry.ErrorSource)
			require.NotNil(t, entry.AccountID)
			require.Equal(t, tc.failed[len(tc.failed)-1], *entry.AccountID)
			require.False(t, entry.IsBusinessLimited)
			require.NotNil(t, entry.UpstreamStatusCode)
			require.Zero(t, *entry.UpstreamStatusCode)
			require.NotNil(t, entry.UpstreamErrorMessage)
			require.Equal(t, service.GrokCredentialUnavailableClientMessage, *entry.UpstreamErrorMessage)
			if tc.status == http.StatusOK {
				require.Equal(t, "Recovered account authentication failure", entry.ErrorMessage)
			} else {
				require.Equal(t, service.GrokCredentialUnavailableClientMessage, entry.ErrorMessage)
			}
			require.NotNil(t, entry.UpstreamErrorsJSON)
			attempts := gjson.Parse(*entry.UpstreamErrorsJSON).Array()
			require.Len(t, attempts, len(tc.failed))
			for i, attempt := range attempts {
				require.Equal(t, tc.failed[i], attempt.Get("account_id").Int())
				require.Equal(t, string(service.GatewayFailureStageAccountAuth), attempt.Get("stage").String())
				require.Equal(t, string(service.GrokCredentialReasonMissing), attempt.Get("reason").String())
				require.Zero(t, attempt.Get("upstream_status_code").Int())
			}
			require.NotContains(t, *entry.UpstreamErrorsJSON, "fixture-ops-access")
			require.NotContains(t, *entry.UpstreamErrorsJSON, "fixture-ops-refresh")
		})
	}
}
