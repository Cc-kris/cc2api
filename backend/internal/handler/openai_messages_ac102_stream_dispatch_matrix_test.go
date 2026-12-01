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
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Streamed (stream:true) Messages routing matrix for ordinary OpenAI API-key
// accounts. The non-streaming table lives in openai_messages_ac102_routing_test.go;
// this file covers the same routing modes with a streamed client request.

const ac102StreamDispatchChatSSE = `data: {"id":"chatcmpl-stream-dispatch","object":"chat.completion.chunk","model":"gpt-5.4","choices":[{"index":0,"delta":{"content":"routing reply"},"finish_reason":"stop"}]}` + "\n\n" +
	`data: {"id":"chatcmpl-stream-dispatch","object":"chat.completion.chunk","model":"gpt-5.4","choices":[],"usage":{"prompt_tokens":21,"completion_tokens":8,"total_tokens":29}}` + "\n\n" +
	"data: [DONE]\n\n"

const ac102StreamDispatchResponsesSSE = `data: {"type":"response.created","response":{"id":"resp_stream_dispatch","object":"response","model":"gpt-5.4","status":"in_progress"}}` + "\n\n" +
	`data: {"type":"response.completed","response":{"id":"resp_stream_dispatch","object":"response","model":"gpt-5.4","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"routing reply"}]}],"usage":{"input_tokens":21,"output_tokens":8}}}` + "\n\n"

func TestOpenAIMessagesAC102_StreamProtocolDispatchMatrix(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		apiOrigin   = "https://ac102-stream-upstream.invalid"
		proxyURL    = "http://ac102-stream-proxy.invalid:3128"
		fastBeta    = "fast-mode-2026-02-01"
		chatURL     = apiOrigin + "/v1/chat/completions"
		responseURL = apiOrigin + "/v1/responses"
		oauthURL    = "https://chatgpt.com/backend-api/codex/responses"
		requestBody = `{"model":"gpt-5.4","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"stream routing prompt"}]}`
		rejection   = `{"error":{"type":"invalid_request_error","message":"fixture rejects stream input"}}`
	)
	for _, tc := range []struct {
		name     string
		mode     openai_compat.ResponsesSupportMode
		supports bool
		wantURL  string
		status   int
	}{
		{"auto unsupported streams Chat", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusOK},
		{"forced Chat streams with proxy and Fast beta", openai_compat.ResponsesSupportModeForceChatCompletions, true, chatURL, http.StatusOK},
		{"auto supported streams Responses", openai_compat.ResponsesSupportModeAuto, true, responseURL, http.StatusOK},
		{"forced Responses overrides negative probe", openai_compat.ResponsesSupportModeForceResponses, false, responseURL, http.StatusOK},
		{"OAuth ignores forced Chat", openai_compat.ResponsesSupportModeForceChatCompletions, false, oauthURL, http.StatusOK},
		{"Responses stream rejection stays on Responses", openai_compat.ResponsesSupportModeAuto, true, responseURL, http.StatusBadRequest},
		{"Chat stream rejection stays on Chat", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusBadRequest},
		{"Chat 429 switches to a Responses account", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusTooManyRequests},
		{"Chat 503 switches to a Responses account", openai_compat.ResponsesSupportModeAuto, false, chatURL, http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const primaryID, secondaryID = 10411, 10412
			account := service.Account{ID: primaryID, Platform: service.PlatformOpenAI, Type: service.AccountTypeAPIKey,
				Status: service.StatusActive, Schedulable: true, Priority: 0, Concurrency: 1,
				Credentials: map[string]any{"api_key": "fixture-stream-credential", "base_url": apiOrigin},
				Extra: map[string]any{
					openai_compat.ExtraKeyResponsesMode:      string(tc.mode),
					openai_compat.ExtraKeyResponsesSupported: tc.supports,
				},
			}
			backup := account
			backup.ID, backup.Priority = secondaryID, 1
			backup.Credentials = map[string]any{"api_key": "fixture-stream-backup-credential", "base_url": apiOrigin}
			backup.Extra = map[string]any{openai_compat.ExtraKeyResponsesMode: string(openai_compat.ResponsesSupportModeForceResponses)}
			wantAuth := "Bearer fixture-stream-credential"
			if tc.wantURL == oauthURL {
				account.Type = service.AccountTypeOAuth
				account.Credentials = map[string]any{"access_token": "fixture-oauth-stream-credential"}
				wantAuth = "Bearer fixture-oauth-stream-credential"
			}
			reply := ac102StreamDispatchResponsesSSE
			if tc.wantURL == chatURL {
				reply = ac102StreamDispatchChatSSE
			}
			status := tc.status
			if status != http.StatusOK {
				reply = rejection
			}
			steps := map[int64][]streamBillingUpstreamStep{primaryID: {{body: reply, status: status}}}
			wantStatus, wantURL, wantAccountID := status, tc.wantURL, int64(primaryID)
			wantSwitch := status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
			if wantSwitch {
				steps[secondaryID] = []streamBillingUpstreamStep{{body: ac102StreamDispatchResponsesSSE}}
				wantStatus, wantURL, wantAccountID = http.StatusOK, responseURL, secondaryID
				wantAuth = "Bearer fixture-stream-backup-credential"
			}
			upstream := &ac102RoutingUpstream{streamBillingUpstream: newStreamBillingUpstream(steps)}
			usage, billing := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			cfg := &config.Config{}
			cfg.Default.RateMultiplier = 1
			cfg.Gateway.MaxAccountSwitches = 2
			forcedChat := tc.mode == openai_compat.ResponsesSupportModeForceChatCompletions && tc.wantURL == chatURL
			var settings *service.SettingService
			policyRepo := &ac102BlockingFastPolicyRepo{}
			if forcedChat {
				account.Proxy = &service.Proxy{ID: 10416, Protocol: "http", Host: "ac102-stream-proxy.invalid", Port: 3128, Status: service.StatusActive}
				account.ProxyID = &account.Proxy.ID
				settings = service.NewSettingService(policyRepo, cfg)
			}
			billingCache := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
			t.Cleanup(billingCache.Stop)
			concurrency := service.NewConcurrencyService(&concurrencyCacheMock{
				acquireUserSlotFn:    func(context.Context, int64, int, string) (bool, error) { return true, nil },
				acquireAccountSlotFn: func(context.Context, int64, int, string) (bool, error) { return true, nil },
			})
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account, backup}},
				usage, billing, nil, nil, nil, nil, cfg, nil, concurrency,
				service.NewBillingService(cfg, nil), nil, billingCache, upstream, &service.DeferredService{},
				nil, nil, nil, nil, settings, nil, nil,
			)
			h := NewOpenAIGatewayHandler(gateway, concurrency, billingCache, &service.APIKeyService{}, nil, nil, nil, cfg)
			group := &service.Group{ID: 10413, Hydrated: true, Platform: service.PlatformOpenAI, Status: service.StatusActive, RateMultiplier: 1, AllowMessagesDispatch: true}
			user := &service.User{ID: 10414, Balance: 10, Concurrency: 1, Status: service.StatusActive}
			key := &service.APIKey{ID: 10415, UserID: user.ID, User: user, Group: group, GroupID: &group.ID, Status: service.StatusActive}
			router := gin.New()
			router.Use(func(c *gin.Context) {
				c.Set(string(middleware.ContextKeyAPIKey), key)
				c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID, Concurrency: 1})
			})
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
				require.Equal(t, "/v1/chat/completions", upstream.requests[0].path)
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
			require.True(t, body.Get("stream").Bool(), "streamed client request must stay streamed upstream")
			if forcedChat {
				require.Equal(t, proxyURL, upstream.proxy)
				require.Equal(t, service.HTTPUpstreamProfileOpenAI, upstream.profile)
				require.Empty(t, upstream.header.Get("anthropic-beta"))
				require.False(t, body.Get("service_tier").Exists(), "Chat-only Messages must not promote the Fast beta to priority")
				require.Zero(t, policyRepo.policyReads, "Chat-only Messages must not consult OpenAI Fast policy")
			}
			if wantURL == chatURL {
				require.False(t, body.Get("input").Exists())
				require.True(t, body.Get("stream_options.include_usage").Bool(), "Chat stream must request final usage")
				require.Equal(t, "stream routing prompt", body.Get("messages.0.content").String())
			} else {
				require.False(t, body.Get("messages").Exists())
				require.Equal(t, "stream routing prompt", body.Get(`input.#(role=="user").content.0.text`).String())
			}

			require.Equal(t, wantStatus, rec.Code, rec.Body.String())
			if wantStatus != http.StatusOK {
				require.True(t, json.Valid(rec.Body.Bytes()), "expected one JSON error, not SSE: %q", rec.Body.String())
				require.Equal(t, "invalid_request_error", gjson.Get(rec.Body.String(), "error.type").String())
				charges, calls := billing.snapshot()
				require.Zero(t, calls)
				require.Empty(t, charges)
				require.Empty(t, usage.snapshot())
				return
			}
			require.Contains(t, rec.Header().Get("Content-Type"), "text/event-stream")
			require.NotContains(t, rec.Body.String(), "event: error")
			require.Contains(t, rec.Body.String(), "routing reply")
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_start\n"))
			require.Equal(t, 1, strings.Count(rec.Body.String(), "event: message_stop\n"))
			require.Equal(t, "gpt-5.4", t36AC102SSEValue(t, rec.Body.String(), "message_start").Get("message.model").String())

			charges, calls := billing.snapshot()
			logs := usage.snapshot()
			require.Equal(t, 1, calls)
			require.Len(t, charges, 1)
			require.Len(t, logs, 1)
			require.Equal(t, wantAccountID, logs[0].AccountID)
			require.Equal(t, wantAccountID, charges[0].AccountID)
			require.Equal(t, 21, logs[0].InputTokens)
			require.Equal(t, 8, logs[0].OutputTokens)
			wantUpstreamEndpoint := EndpointResponses
			if wantURL == chatURL {
				wantUpstreamEndpoint = EndpointChatCompletions
			}
			require.Equal(t, EndpointMessages, requireAC102Endpoint(t, logs[0].InboundEndpoint))
			require.Equal(t, wantUpstreamEndpoint, requireAC102Endpoint(t, logs[0].UpstreamEndpoint))
		})
	}
}
