package handler

import (
	"io"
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

type kimiResponsesBillingTransport func(*http.Request) (*http.Response, error)

func (f kimiResponsesBillingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// A Responses-configured Kimi account without a Responses URL is a legacy
// Chat bridge account. Exercise both routes through the handler and settlement.
func TestKimiNativeResponsesHandlerRecordsUsageAndSettlement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const (
		model         = "kimi-k2"
		responsesBase = "https://kimi-responses.invalid/v1"
		chatBase      = "https://kimi-chat.invalid/v1"
		prompt        = "synthetic AC103 prompt"
	)
	for _, tc := range []struct {
		name, wantURL, wantEndpoint, response string
		native                                bool
		inputTokens, outputTokens             int
	}{
		{
			name: "native_responses", native: true,
			wantURL: responsesBase + "/responses", wantEndpoint: EndpointResponses,
			response:    `{"id":"resp_kimi_fixture","object":"response","model":"kimi-k2","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":3,"total_tokens":10}}`,
			inputTokens: 7, outputTokens: 3,
		},
		{
			name:    "legacy_without_responses_url_uses_chat",
			wantURL: chatBase + "/chat/completions", wantEndpoint: EndpointChatCompletions,
			response:    `{"id":"chatcmpl-kimi-fixture","object":"chat.completion","model":"kimi-k2","choices":[{"index":0,"message":{"role":"assistant","content":"synthetic reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":5,"total_tokens":16}}`,
			inputTokens: 11, outputTokens: 5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &service.Group{ID: 10301, Platform: service.PlatformKimi, Status: service.StatusActive, Hydrated: true, RateMultiplier: 1}
			user := &service.User{ID: 10302, Status: service.StatusActive, Balance: 10}
			key := &service.APIKey{ID: 10303, UserID: user.ID, User: user, GroupID: &group.ID, Group: group, Status: service.StatusActive}
			baseURLs := map[string]any{service.OpenAIAPIProtocolChat: chatBase}
			if tc.native {
				baseURLs[service.OpenAIAPIProtocolResponses] = responsesBase
			}
			account := service.Account{
				ID: 10304, Platform: service.PlatformKimi, Type: service.AccountTypeAPIKey, GroupIDs: []int64{group.ID},
				Status: service.StatusActive, Schedulable: true, Concurrency: 1,
				Credentials: map[string]any{
					"api_key": "fixture-kimi-key", "api_protocol": service.OpenAIAPIProtocolResponses, "api_base_urls": baseURLs,
				},
			}
			var upstreamCalls int
			upstream := &openAIWSInMemoryHTTPUpstream{client: &http.Client{Transport: kimiResponsesBillingTransport(func(req *http.Request) (*http.Response, error) {
				upstreamCalls++
				require.Equal(t, http.MethodPost, req.Method)
				require.Equal(t, tc.wantURL, req.URL.String())
				defer req.Body.Close()
				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				payload := gjson.ParseBytes(body)
				require.Equal(t, model, payload.Get("model").String())
				if tc.native {
					require.Equal(t, prompt, payload.Get("input").String())
					require.False(t, payload.Get("messages").Exists())
				} else {
					require.Equal(t, "user", payload.Get("messages.0.role").String())
					require.Contains(t, payload.Get("messages.0.content").String(), prompt)
					require.False(t, payload.Get("input").Exists())
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}, "X-Request-Id": {"fixture-kimi-upstream"}},
					Body:       io.NopCloser(strings.NewReader(tc.response)),
				}, nil
			})}}

			cfg := &config.Config{RunMode: config.RunModeStandard}
			cfg.Default.RateMultiplier = 1
			billingService := service.NewBillingService(cfg, nil)
			// Price via an in-memory channel so the real settlement computes a
			// nonzero charge without a downloaded catalog or configured database.
			inputPrice, outputPrice := 2e-6, 3e-6
			channels := service.NewChannelService(&openAIWSUsageHandlerChannelRepoStub{
				channels: []service.Channel{{
					ID: 10305, Name: "fixture-kimi-pricing", Status: service.StatusActive, GroupIDs: []int64{group.ID},
					ModelPricing: []service.ChannelModelPricing{{
						Platform: service.PlatformKimi, Models: []string{model}, BillingMode: service.BillingModeToken,
						InputPrice: &inputPrice, OutputPrice: &outputPrice,
					}},
				}},
				groupPlatforms: map[int64]string{group.ID: service.PlatformKimi},
			}, nil, nil, nil)
			// Bypass eligibility I/O only; the gateway remains in standard mode.
			eligibility := service.NewBillingCacheService(nil, nil, nil, nil, nil, nil, &config.Config{RunMode: config.RunModeSimple}, nil)
			t.Cleanup(eligibility.Stop)
			usage, ledger := &streamBillingUsageLogRepo{}, newStreamBillingRepo()
			gateway := service.NewOpenAIGatewayService(
				&openAIWSSilentRetryAccountRepoStub{accounts: []service.Account{account}}, usage, ledger, nil, nil, nil,
				nil, cfg, nil, nil, billingService, nil, eligibility, upstream, &service.DeferredService{},
				nil, service.NewModelPricingResolver(channels, billingService), channels, nil, nil, nil, nil,
			)
			// No worker pool: the handler executes the real recording closure synchronously.
			h := NewOpenAIGatewayHandler(gateway, service.NewConcurrencyService(nil), eligibility, &service.APIKeyService{}, nil, nil, nil, cfg)
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequestWithContext(t.Context(), http.MethodPost, EndpointResponses,
				strings.NewReader(`{"model":"`+model+`","stream":false,"input":"`+prompt+`"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Set(string(middleware.ContextKeyAPIKey), key)
			c.Set(string(middleware.ContextKeyUser), middleware.AuthSubject{UserID: user.ID})

			h.Responses(c)

			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, 1, upstreamCalls)
			require.Equal(t, "response", gjson.GetBytes(rec.Body.Bytes(), "object").String())

			logs := usage.snapshot()
			require.Len(t, logs, 1)
			row := logs[0]
			require.NotEmpty(t, row.RequestID)
			require.Equal(t, account.ID, row.AccountID)
			require.Equal(t, key.ID, row.APIKeyID)
			require.Equal(t, user.ID, row.UserID)
			require.Equal(t, model, row.RequestedModel)
			require.NotNil(t, row.InboundEndpoint)
			require.Equal(t, EndpointResponses, *row.InboundEndpoint)
			require.NotNil(t, row.UpstreamEndpoint)
			require.Equal(t, tc.wantEndpoint, *row.UpstreamEndpoint)
			require.Equal(t, tc.inputTokens, row.InputTokens)
			require.Equal(t, tc.outputTokens, row.OutputTokens)

			charges, calls := ledger.snapshot()
			require.Equal(t, 1, calls)
			require.Len(t, charges, 1)
			charge := charges[0]
			require.Equal(t, row.RequestID, charge.RequestID)
			require.Equal(t, account.ID, charge.AccountID)
			require.Equal(t, key.ID, charge.APIKeyID)
			require.Equal(t, user.ID, charge.UserID)
			require.Equal(t, tc.inputTokens, charge.InputTokens)
			require.Equal(t, tc.outputTokens, charge.OutputTokens)
			wantCost := float64(tc.inputTokens)*inputPrice + float64(tc.outputTokens)*outputPrice
			require.InDelta(t, wantCost, row.ActualCost, 1e-12)
			require.InDelta(t, wantCost, charge.BalanceCost, 1e-12)
		})
	}
}
