package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Capture identity and destination without a network transport. The shared
// harness supplies the deterministic reply and captures the consumed body.
type ac102RoutingUpstream struct {
	*streamBillingUpstream
	method, url, proxy string
	header             http.Header
	profile            service.HTTPUpstreamProfile
}

func (u *ac102RoutingUpstream) Do(req *http.Request, proxy string, id int64, concurrency int) (*http.Response, error) {
	u.method, u.url, u.proxy = req.Method, req.URL.String(), proxy
	u.header = req.Header.Clone()
	u.profile = service.HTTPUpstreamProfileFromContext(req.Context())
	return u.streamBillingUpstream.Do(req, proxy, id, concurrency)
}

func (u *ac102RoutingUpstream) DoWithTLS(req *http.Request, proxy string, id int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxy, id, concurrency)
}

type ac102BlockingFastPolicyRepo struct {
	service.SettingRepository
	policyReads int
}

func (r *ac102BlockingFastPolicyRepo) GetValue(_ context.Context, key string) (string, error) {
	if key != service.SettingKeyOpenAIFastPolicySettings {
		return "", service.ErrSettingNotFound
	}
	r.policyReads++
	return `{"rules":[{"service_tier":"priority","action":"block","scope":"all"}]}`, nil
}

func TestOpenAIMessagesAC102_HandlerProtocolDispatch(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		apiOrigin   = "https://ac102-upstream.invalid"
		proxyURL    = "http://ac102-proxy.invalid:3128"
		fastBeta    = "fast-mode-2026-02-01"
		chatURL     = apiOrigin + "/v1/chat/completions"
		responseURL = apiOrigin + "/v1/responses"
		oauthURL    = "https://chatgpt.com/backend-api/codex/responses"
		requestBody = `{"model":"gpt-5.4","max_tokens":64,"stream":false,"messages":[{"role":"user","content":"routing prompt"}]}`
		chatReply   = `{"id":"chatcmpl-routing","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"message":{"role":"assistant","content":"routing reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":21,"completion_tokens":8,"total_tokens":29}}`
		responses   = `data: {"type":"response.completed","response":{"id":"resp_routing","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"routing reply"}]}],"usage":{"input_tokens":21,"output_tokens":8}}}` + "\n\n"
		rejection   = `{"error":{"type":"invalid_request_error","message":"fixture rejects input"}}`
	)
	for _, tc := range []struct {
		name     string
		mode     openai_compat.ResponsesSupportMode
		supports bool
		wantURL  string
		status   int
	}{
		{"auto unsupported", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusOK},
		{"forced Chat with proxy and Fast beta", openai_compat.ResponsesSupportModeForceChatCompletions, true, chatURL, http.StatusOK},
		{"auto supported", openai_compat.ResponsesSupportModeAuto, true, responseURL, http.StatusOK},
		{"forced Responses overrides negative probe", openai_compat.ResponsesSupportModeForceResponses, false, responseURL, http.StatusOK},
		{"OAuth ignores forced Chat", openai_compat.ResponsesSupportModeForceChatCompletions, false, oauthURL, http.StatusOK},
		{"Responses rejection does not dispatch to Chat", openai_compat.ResponsesSupportModeAuto, true, responseURL, http.StatusBadRequest},
		{"Chat rejection does not switch accounts", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusBadRequest},
		{"Chat 429 switches to a Responses account", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusTooManyRequests},
		{"Chat 503 switches to a Responses account", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const primaryID, secondaryID = 10211, 10212
			account := service.Account{ID: primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-api-credential", "base_url": apiOrigin},
				Extra: map[string]any{
					openai_compat.ExtraKeyResponsesMode:      string(tc.mode),
					openai_compat.ExtraKeyResponsesSupported: tc.supports,
				},
			}
			backup := account
			backup.ID, backup.Priority = secondaryID, 1
			backup.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceChatCompletions)}
			wantAuth := "Bearer fixture-api-credential"
			if tc.wantURL == oauthURL {
				account.Type = service.AccountTypeOAuth
				account.Credentials = map[string]any{"access_token": "fixture-oauth-credential"}
				wantAuth = "Bearer fixture-oauth-credential"
			}
			reply := responses
			if tc.wantURL == chatURL {
				reply = chatReply
			}
			if tc.status != http.StatusOK {
				reply = rejection
			}
			steps := map[int64][]streamBillingUpstreamStep{primaryID: {{body: reply, status: tc.status}}}
			wantStatus, wantURL, wantAccountID := tc.status, tc.wantURL, int64(primaryID)
			wantSwitch := tc.status == http.StatusTooManyRequests || tc.status == http.StatusServiceUnavailable
			if wantSwitch {
				backup.Extra[openai_compat.ExtraKeyResponsesMode] = string(openai_compat.ResponsesSupportModeForceResponses)
				steps[secondaryID] = []streamBillingUpstreamStep{{body: responses}}
				wantStatus, wantURL, wantAccountID = http.StatusOK, responseURL, secondaryID
			}
			upstream := &ac102RoutingUpstream{streamBillingUpstream: newStreamBillingUpstream(steps)}
			usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			cfg := &config.Config{}
			forcedChat := tc.mode == openai_compat.ResponsesSupportModeForceChatCompletions && tc.wantURL == chatURL
			var settings *service.SettingService
			policyRepo := &ac102BlockingFastPolicyRepo{}
			if forcedChat {
				account.Proxy = &service.Proxy{ID: 10216, Protocol: "http", Host: "ac102-proxy.invalid", Port: 3128, Status: service.StatusActive}
				account.ProxyID = &account.Proxy.ID
				settings = service.NewSettingService(policyRepo, cfg)
			}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 2
			cache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
			t.Cleanup(cache.Stop)
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account, backup}},
				usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, cache, upstream, &service.DeferredService{},
				nil, nil, nil, nil, settings, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, concurrency, cache, &service.APIKeyService{}, nil, nil, nil, cfg)
			group := &service.Group{ID: 10213, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, AllowMessagesDispatch: true}
			user := &service.User{ID: 10214, Balance: 10, Concurrency: 1, Status: service.StatusActive}
			key := &service.APIKey{ID: 10215, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}
			opsRow := tc.wantURL == chatURL && tc.status != http.StatusOK
			var opsCaptured chan *service.OpsInsertErrorLogInput
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
			})
			if opsRow {
				resetOpsErrorLoggerStateForTest(t)
				t.Cleanup(func() { resetOpsErrorLoggerStateForTest(t) })
				opsCaptured = make(chan *service.OpsInsertErrorLogInput, 4)
				opsCfg := &config.Config{}
				opsCfg.Ops.Enabled = true
				ops := service.NewOpsService(&opsErrorLoggerRepoStub{
					insertErrorLogFn: func(_ context.Context, in *service.OpsInsertErrorLogInput) (int64, error) {
						opsCaptured <- in
						return 1, nil
					},
				}, nil, opsCfg, nil, nil, nil, nil, nil, nil, nil, nil)
				router.Use(OpsErrorLoggerMiddleware(ops))
			}
			router.POST("/v1/messages", h.Messages)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/messages", strings.NewReader(requestBody))
			if forcedChat {
				req.Header.Set("anthropic-beta", fastBeta)
			}
			router.ServeHTTP(rec, req)

			require.Equal(t, 1, upstream.callCount(primaryID), "no same-account replay")
			if wantSwitch {
				require.Len(t, upstream.requests, 2, "one pre-output account switch")
				require.Equal(t, int64(primaryID), upstream.requests[0].accountID)
				require.Equal(t, "/v1/chat/completions", upstream.requests[0].path)
				firstBody := gjson.ParseBytes(upstream.requests[0].body)
				require.Equal(t, "routing prompt", firstBody.Get("messages.0.content").String())
				require.False(t, firstBody.Get("input").Exists())
			} else {
				require.Len(t, upstream.requests, 1, "neither retry nor reroute this request")
			}
			last := upstream.requests[len(upstream.requests)-1]
			require.Equal(t, wantAccountID, last.accountID)
			require.Equal(t, http.MethodPost, upstream.method)
			require.Equal(t, wantURL, upstream.url)
			require.Equal(t, wantAuth, upstream.header.Get("Authorization"))
			body := gjson.ParseBytes(last.body)
			require.Equal(t, "gpt-5.4", body.Get("model").String())
			if forcedChat {
				require.Equal(t, proxyURL, upstream.proxy)
				require.Equal(t, service.HTTPUpstreamProfileOpenAI, upstream.profile)
				require.Equal(t, "application/json", upstream.header.Get("Content-Type"))
				require.Equal(t, "application/json", upstream.header.Get("Accept"))
				require.Empty(t, upstream.header.Get("anthropic-beta"))
				require.False(t, body.Get("service_tier").Exists(), "Chat-only Messages must not promote the Fast beta to priority")
				require.Zero(t, policyRepo.policyReads, "Chat-only Messages must not consult OpenAI Fast policy")
			}
			if wantURL == chatURL {
				require.False(t, body.Get("input").Exists())
				require.False(t, body.Get("stream").Bool())
				require.Equal(t, "routing prompt", body.Get("messages.0.content").String())
			} else {
				require.False(t, body.Get("messages").Exists())
				require.True(t, body.Get("stream").Bool())
				require.Equal(t, "routing prompt", body.Get(`input.#(role=="user").content.0.text`).String())
			}

			require.Equal(t, wantStatus, rec.Code, rec.Body.String())
			if opsRow {
				require.True(t, StopOpsErrorLogWorkers())
				require.Len(t, opsCaptured, 1, "exactly one Ops record")
				entry := <-opsCaptured
				require.Equal(t, wantStatus, entry.StatusCode)
				require.Equal(t, service.PlatformOpenAI, entry.Platform)
				require.Equal(t, "/v1/messages", entry.RequestPath)
				require.NotNil(t, entry.AccountID)
				require.EqualValues(t, primaryID, *entry.AccountID, "Ops record attributes the failed primary account, not the successful fallback")
				for _, got := range []string{entry.ErrorBody, entry.ErrorMessage, rec.Body.String()} {
					require.NotContains(t, got, "routing prompt")
					require.NotContains(t, got, "fixture-api-credential")
				}
				if wantSwitch {
					require.NotNil(t, entry.UpstreamStatusCode)
					require.Equal(t, tc.status, *entry.UpstreamStatusCode)
					require.Contains(t, entry.ErrorMessage, "Recovered upstream error")
					require.NotNil(t, entry.UpstreamErrorsJSON)
					events := gjson.Parse(*entry.UpstreamErrorsJSON)
					require.Len(t, events.Array(), 1, "one failed attempt recorded")
					require.EqualValues(t, primaryID, events.Array()[0].Get("account_id").Int())
					require.EqualValues(t, tc.status, events.Array()[0].Get("upstream_status_code").Int())
					require.Equal(t, "failover", events.Array()[0].Get("kind").String())
				} else {
					require.NotNil(t, entry.UpstreamStatusCode)
					require.Equal(t, http.StatusBadRequest, *entry.UpstreamStatusCode)
				}
			}
			public := gjson.ParseBytes(rec.Body.Bytes())
			charges, calls := billing.snapshot()
			logs := usage.snapshot()
			if wantStatus != http.StatusOK {
				require.True(t, json.Valid(rec.Body.Bytes()), "expected one JSON error, not JSON followed by SSE: %q", rec.Body.String())
				require.Contains(t, rec.Header().Get("Content-Type"), "application/json")
				require.Equal(t, "error", public.Get("type").String())
				require.Equal(t, "invalid_request_error", public.Get("error.type").String())
				require.Equal(t, "fixture rejects input", public.Get("error.message").String())
				require.Zero(t, calls)
				require.Empty(t, logs)
				return
			}
			require.Equal(t, "gpt-5.4", public.Get("model").String())
			require.Equal(t, "routing reply", public.Get("content.0.text").String())
			require.EqualValues(t, 21, public.Get("usage.input_tokens").Int())
			require.EqualValues(t, 8, public.Get("usage.output_tokens").Int())
			require.Equal(t, 1, calls)
			require.Len(t, charges, 1)
			require.Len(t, logs, 1)
			require.Equal(t, wantAccountID, logs[0].AccountID)
			wantUpstreamEndpoint := EndpointResponses
			if wantURL == chatURL {
				wantUpstreamEndpoint = EndpointChatCompletions
			}
			require.Equal(t, EndpointMessages, requireAC102Endpoint(t, logs[0].InboundEndpoint))
			require.Equal(t, wantUpstreamEndpoint, requireAC102Endpoint(t, logs[0].UpstreamEndpoint))
			if wantSwitch {
				require.NotContains(t, rec.Body.String(), "fixture rejects input")
				require.Equal(t, wantAccountID, charges[0].AccountID)
				require.Len(t, logs[0].UpstreamAttempts, 1, "failed attempt observed no billable usage")
				require.Equal(t, wantAccountID, logs[0].UpstreamAttempts[0].AccountID)
			}
			require.Equal(t, 21, logs[0].InputTokens)
			require.Equal(t, 8, logs[0].OutputTokens)
		})
	}
}

func requireAC102Endpoint(t *testing.T, endpoint *string) string {
	t.Helper()
	require.NotNil(t, endpoint)
	return *endpoint
}
