//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func openCodeMappedTestAccount() *Account {
	return &Account{
		ID:          801,
		Name:        "oc",
		Platform:    PlatformOpenCodeGo,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":      "sk-opencode",
			"account_mode": AccountModeZen,
			"api_protocol": APIProtocolAdaptive,
			"base_url":     "https://opencode.ai/zen/v1",
			"api_base_urls": map[string]any{
				APIProtocolChatCompletions: "https://opencode.ai/zen/v1",
				APIProtocolAnthropic:       "https://opencode.ai/zen",
				APIProtocolResponses:       "https://opencode.ai/zen/v1",
			},
			"model_mapping": map[string]any{
				"opencode/muse-spark-1.3-contributior-free": "muse-spark-1.3-contributior-free",
				"opencode/claude-sonnet-4":                  "claude-sonnet-4",
				"opencode/glm-5.3":                          "glm-5.3",
			},
		},
	}
}

func TestOpenCodeGatewayAppliesMappedModelOnceAndKeepsClientModel(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name            string
		path            string
		body            string
		wantURL         string
		wantUpstream    string
		wantClientModel string
		forward         func(*OpenAIGatewayService, *gin.Context, *Account, []byte) (*OpenAIForwardResult, error)
		upstream        *http.Response
	}{
		{
			name:            "responses muse-spark",
			path:            "/v1/responses",
			body:            `{"model":"opencode/muse-spark-1.3-contributior-free","stream":false,"input":"hi"}`,
			wantURL:         "https://opencode.ai/zen/v1/responses",
			wantUpstream:    "muse-spark-1.3-contributior-free",
			wantClientModel: "opencode/muse-spark-1.3-contributior-free",
			upstream: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid-oc-responses"}},
				Body: io.NopCloser(strings.NewReader(
					`{"id":"resp_oc","object":"response","model":"muse-spark-1.3-contributior-free","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`,
				)),
			},
			forward: func(svc *OpenAIGatewayService, c *gin.Context, account *Account, body []byte) (*OpenAIForwardResult, error) {
				SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
				return svc.Forward(context.Background(), c, account, body)
			},
		},
		{
			name:            "chat completions glm",
			path:            "/v1/chat/completions",
			body:            `{"model":"opencode/glm-5.3","stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			wantURL:         "https://opencode.ai/zen/v1/chat/completions",
			wantUpstream:    "glm-5.3",
			wantClientModel: "opencode/glm-5.3",
			upstream: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"rid-oc-cc"}},
				Body: io.NopCloser(strings.NewReader(
					`{"id":"chatcmpl_oc","object":"chat.completion","model":"glm-5.3","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`,
				)),
			},
			forward: func(svc *OpenAIGatewayService, c *gin.Context, account *Account, body []byte) (*OpenAIForwardResult, error) {
				return svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
			},
		},
		{
			name:            "messages claude",
			path:            "/v1/messages",
			body:            `{"model":"opencode/claude-sonnet-4","max_tokens":32,"stream":false,"messages":[{"role":"user","content":"hi"}]}`,
			wantURL:         "https://opencode.ai/zen/v1/messages",
			wantUpstream:    "claude-sonnet-4",
			wantClientModel: "opencode/claude-sonnet-4",
			upstream: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}, "request-id": []string{"rid-oc-msg"}},
				Body: io.NopCloser(strings.NewReader(
					`{"id":"msg_oc","type":"message","role":"assistant","model":"claude-sonnet-4","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`,
				)),
			},
			forward: func(svc *OpenAIGatewayService, c *gin.Context, account *Account, body []byte) (*OpenAIForwardResult, error) {
				return svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream := &httpUpstreamRecorder{resp: tt.upstream}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, tt.path, bytes.NewReader([]byte(tt.body)))
			c.Request.Header.Set("Content-Type", "application/json")

			res, err := tt.forward(svc, c, openCodeMappedTestAccount(), []byte(tt.body))
			require.NoError(t, err)
			require.NotNil(t, res)
			require.NotNil(t, upstream.lastReq)
			require.Equal(t, tt.wantURL, upstream.lastReq.URL.String())
			require.Equal(t, tt.wantUpstream, gjson.GetBytes(upstream.lastBody, "model").String())
			require.Equal(t, tt.wantClientModel, res.Model, "result.Model must preserve original client model")
		})
	}
}

func TestOpenCodeBillingFilterAndLocalCountTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{}
	apiKey := &APIKey{Group: &Group{ID: 1, Platform: PlatformOpenCodeGo}}
	account := &Account{ID: 3, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}

	filtered := svc.filterCNProviderBillingModelCandidates(context.Background(), account, apiKey,
		[]string{"claude-sonnet-4-5", "muse-spark-1.3-contributor-free"})
	require.Equal(t, []string{"muse-spark-1.3-contributor-free"}, filtered)

	// Empty candidate list returns ErrModelPricingUnavailable so RecordUsage records zero-cost safely.
	_, err := svc.calculateOpenAIRecordUsageCost(context.Background(), &OpenAIForwardResult{}, apiKey, nil, 1, 1, 1, UsageTokens{InputTokens: 10, OutputTokens: 5}, "", false)
	require.ErrorIs(t, err, ErrModelPricingUnavailable)

	// Messages dispatch skips OpenAI gpt-5.x default mapping for OpenCode groups.
	require.Empty(t, (&Group{Platform: PlatformOpenCodeGo}).ResolveMessagesDispatchModel("claude-sonnet-4-5"))

	// ForwardCountTokensAsAnthropic estimates locally with zero upstream HTTP calls.
	upstream := &httpUpstreamRecorder{err: errors.New("unexpected upstream call")}
	svc.httpUpstream = upstream
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"minimax-m3","messages":[{"role":"user","content":"hello world"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(body))
	require.NoError(t, svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, body, ""))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Positive(t, gjson.GetBytes(rec.Body.Bytes(), "input_tokens").Int())
	require.Empty(t, upstream.requests)
}

func TestOpenCodeDeepSeekRolesAndReasoningPlaceholders(t *testing.T) {
	// Developer role normalization applies to DeepSeek models on OpenCode (platform or official host),
	// leaves non-DeepSeek OpenCode models untouched, and preserves original slice immutably.
	body := []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"developer","content":"rules"},{"role":"user","content":"hi"}]}`)
	orig := bytes.Clone(body)
	ocAcc := &Account{Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
	got, err := normalizeStrictChatDeveloperRoles(ocAcc, "https://opencode.ai/zen/go/v1/chat/completions", body)
	require.NoError(t, err)
	require.Equal(t, "system", gjson.GetBytes(got, "messages.0.role").String())
	require.Equal(t, orig, body)

	oaToOpenCode := &Account{Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	got2, err := normalizeStrictChatDeveloperRoles(oaToOpenCode, "https://opencode.ai/zen/v1/chat/completions", body)
	require.NoError(t, err)
	require.Equal(t, "system", gjson.GetBytes(got2, "messages.0.role").String())

	nonDeepSeek := []byte(`{"model":"glm-5.3","messages":[{"role":"developer","content":"rules"}]}`)
	got3, err := normalizeStrictChatDeveloperRoles(ocAcc, "https://opencode.ai/zen/go/v1/chat/completions", nonDeepSeek)
	require.NoError(t, err)
	require.Equal(t, "developer", gjson.GetBytes(got3, "messages.0.role").String())

	// DeepSeek reasoning placeholder injection for assistant tool_calls messages on OpenCode.
	toolBody := []byte(`{"model":"deepseek-v4-pro","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]}]}`)
	toolOrig := bytes.Clone(toolBody)
	withReasoning := ensureDeepSeekChatReasoningPlaceholders(ocAcc, toolBody)
	require.True(t, gjson.GetBytes(withReasoning, "messages.1.reasoning_content").Exists())
	require.Equal(t, toolOrig, toolBody)

	// OpenAI API-key account targeting official opencode.ai also injects reasoning placeholder for DeepSeek models.
	oaToOpenCodeWithURL := &Account{
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://opencode.ai/zen/v1"},
	}
	withReasoningOA := ensureDeepSeekChatReasoningPlaceholders(oaToOpenCodeWithURL, toolBody)
	require.True(t, gjson.GetBytes(withReasoningOA, "messages.1.reasoning_content").Exists())
}

type openCodeRateLimitRepoStub struct {
	AccountRepository
	setErrorCalled      bool
	setTempUnschedUntil time.Time
	setRateLimitUntil   time.Time
}

func (r *openCodeRateLimitRepoStub) SetError(_ context.Context, _ int64, _ string) error {
	r.setErrorCalled = true
	return nil
}
func (r *openCodeRateLimitRepoStub) SetTempUnschedulable(_ context.Context, _ int64, until time.Time, _ string) error {
	r.setTempUnschedUntil = until
	return nil
}
func (r *openCodeRateLimitRepoStub) SetRateLimited(_ context.Context, _ int64, resetAt time.Time) error {
	r.setRateLimitUntil = resetAt
	return nil
}

func TestOpenCodeRateLimitBoundaries_Zen402_CF1010_Go429(t *testing.T) {
	// 1. Zen 402 enters recoverable insufficient-balance cooldown (NOT permanent SetError).
	repo := &openCodeRateLimitRepoStub{}
	rl := &RateLimitService{accountRepo: repo}
	zenAcc := &Account{ID: 1, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModeZen}}
	shouldDisable := rl.HandleUpstreamError(context.Background(), zenAcc, http.StatusPaymentRequired, nil, []byte(`{"error":{"message":"insufficient balance"}}`))
	require.True(t, shouldDisable)
	require.False(t, repo.setErrorCalled, "Zen 402 must not permanently mark account error")
	require.False(t, repo.setTempUnschedUntil.IsZero(), "Zen 402 must apply recoverable temp-unschedulable cooldown")

	// 2. Cloudflare 1010 skips account penalty completely.
	repoCF := &openCodeRateLimitRepoStub{}
	rlCF := &RateLimitService{accountRepo: repoCF}
	goAcc := &Account{ID: 2, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
	cfDisable := rlCF.HandleUpstreamError(context.Background(), goAcc, http.StatusForbidden, nil, []byte(`error code: 1010`))
	require.False(t, cfDisable)
	require.False(t, repoCF.setErrorCalled)
	require.True(t, repoCF.setTempUnschedUntil.IsZero())

	// 3. OpenCode Go 429 GoUsageLimitError parses human-readable reset duration.
	repo429 := &openCodeRateLimitRepoStub{}
	rl429 := &RateLimitService{accountRepo: repo429}
	before := time.Now()
	rl429.HandleUpstreamError(context.Background(), goAcc, http.StatusTooManyRequests, http.Header{}, []byte(`{"error":{"type":"GoUsageLimitError","message":"Weekly usage limit reached. Resets in 2 days."}}`))
	require.True(t, repo429.setRateLimitUntil.After(before.Add(47*time.Hour)))
	require.True(t, repo429.setRateLimitUntil.Before(before.Add(49*time.Hour)))
}

func TestOpenCodeRecordUsage_SalesPricingV2_ClaudeProtection(t *testing.T) {
	const claudeModel = "claude-sonnet-4"

	newSalesPricingOpenCodeGateway := func(t *testing.T, version SalesPricingVersion, group *Group, channels *ChannelService) (*OpenAIGatewayService, *openAIRecordUsageLogRepoStub) {
		t.Helper()
		repo := &openAIRecordUsageLogRepoStub{inserted: true}
		gw := newCompositeBillableUsageService(t, repo, group)
		gw.settingService = NewSettingService(&salesPricingSettingRepoStub{values: map[string]string{
			SettingKeySalesPricingResolverEnabled: "true",
			SettingKeySalesPricingVersion:         string(version),
		}}, nil)
		if channels != nil {
			gw.channelService = channels
			gw.resolver = NewModelPricingResolver(channels, gw.billingService, &compositeBillableGroupRepo{group: group})
		}
		// Verify built-in Claude fallback pricing is indeed non-zero so zero-cost cases prove fallback is blocked.
		basePricing, err := gw.billingService.GetModelPricing(claudeModel)
		require.NoError(t, err)
		require.NotNil(t, basePricing)
		require.Positive(t, basePricing.InputPricePerToken)
		return gw, repo
	}

	t.Run("case A: Sales Pricing V2 without explicit channel pricing preserves zero cost for OpenCode Claude", func(t *testing.T) {
		groupID := int64(9801)
		group := &Group{ID: groupID, Platform: PlatformOpenCodeGo, RateMultiplier: 1.5}
		gw, repo := newSalesPricingOpenCodeGateway(t, SalesPricingVersionV2, group, nil)

		account := &Account{ID: 9811, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
		apiKey := &APIKey{ID: 9821, GroupID: &groupID, Group: group}
		err := gw.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "req-opencode-v2-zero",
				Model:         claudeModel,
				UpstreamModel: claudeModel,
				Usage:         OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
			},
			APIKey:  apiKey,
			User:    &User{ID: 9831},
			Account: account,
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel: claudeModel,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, repo.lastLog)
		require.Zero(t, repo.lastLog.TotalCost, "Sales Pricing V2 must not bill built-in Claude fallback on OpenCode without explicit channel pricing")
		require.Zero(t, repo.lastLog.ActualCost, "Sales Pricing V2 must preserve ActualCost=0 on OpenCode without explicit channel pricing")
		if repo.lastLog.UsageListValue != nil {
			require.True(t, repo.lastLog.UsageListValue.IsZero(), "UsageListValue must remain zero")
		}
	})

	t.Run("case B: Sales Pricing V2 with explicit channel pricing bills configured rate for OpenCode Claude", func(t *testing.T) {
		groupID := int64(9802)
		group := &Group{ID: groupID, Platform: PlatformOpenCodeGo, RateMultiplier: 1.5}
		inPrice := 2e-6
		outPrice := 8e-6
		channels := NewChannelService(nil, nil, nil, nil)
		channels.cache.Store(populateChannelCache([]Channel{{
			ID:       9840,
			Status:   StatusActive,
			GroupIDs: []int64{groupID},
			ModelPricing: []ChannelModelPricing{{
				Platform:    PlatformOpenCodeGo,
				Models:      []string{claudeModel},
				BillingMode: BillingModeToken,
				InputPrice:  &inPrice,
				OutputPrice: &outPrice,
			}},
		}}, map[int64]string{groupID: PlatformOpenCodeGo}))

		gw, repo := newSalesPricingOpenCodeGateway(t, SalesPricingVersionV2, group, channels)
		account := &Account{ID: 9812, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
		apiKey := &APIKey{ID: 9822, GroupID: &groupID, Group: group}
		err := gw.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "req-opencode-v2-explicit",
				Model:         claudeModel,
				UpstreamModel: claudeModel,
				Usage:         OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
			},
			APIKey:  apiKey,
			User:    &User{ID: 9832},
			Account: account,
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel: claudeModel,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, repo.lastLog)
		require.NotNil(t, repo.lastLog.SalesPricingVersion)
		require.Equal(t, string(SalesPricingVersionV2), *repo.lastLog.SalesPricingVersion)
		wantTotal := 1000*inPrice + 500*outPrice
		require.InDelta(t, wantTotal, repo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, wantTotal*1.5, repo.lastLog.ActualCost, 1e-12)
	})

	t.Run("case C: Sales Pricing Shadow without explicit pricing preserves zero cost for OpenCode Claude", func(t *testing.T) {
		groupID := int64(9803)
		group := &Group{ID: groupID, Platform: PlatformOpenCodeGo, RateMultiplier: 1.5}
		gw, repo := newSalesPricingOpenCodeGateway(t, SalesPricingVersionShadow, group, nil)

		account := &Account{ID: 9813, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
		apiKey := &APIKey{ID: 9823, GroupID: &groupID, Group: group}
		err := gw.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "req-opencode-shadow-zero",
				Model:         claudeModel,
				UpstreamModel: claudeModel,
				Usage:         OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
			},
			APIKey:  apiKey,
			User:    &User{ID: 9833},
			Account: account,
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel: claudeModel,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, repo.lastLog)
		require.Zero(t, repo.lastLog.TotalCost)
		require.Zero(t, repo.lastLog.ActualCost)
		if repo.lastLog.UsageListValue != nil {
			require.True(t, repo.lastLog.UsageListValue.IsZero())
		}
		require.Nil(t, repo.lastLog.SalesPricingShadowSnapshot, "shadow must not record built-in Claude fallback pricing")
		require.Nil(t, repo.lastLog.SalesPricingShadowDelta)
	})

	t.Run("case D: Sales Pricing V2 with explicit group pricing bills configured group rate for OpenCode Claude", func(t *testing.T) {
		groupID := int64(9804)
		group := &Group{
			ID:             groupID,
			Platform:       PlatformOpenCodeGo,
			RateMultiplier: 1.5,
			ModelPricing: map[string]GroupModelPricing{
				claudeModel: {
					Input:  "1.5e-6",
					Output: "6e-6",
				},
			},
		}
		gw, repo := newSalesPricingOpenCodeGateway(t, SalesPricingVersionV2, group, nil)
		account := &Account{ID: 9814, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
		apiKey := &APIKey{ID: 9824, GroupID: &groupID, Group: group}
		err := gw.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "req-opencode-v2-group-explicit",
				Model:         claudeModel,
				UpstreamModel: claudeModel,
				Usage:         OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
			},
			APIKey:  apiKey,
			User:    &User{ID: 9834},
			Account: account,
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel: claudeModel,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, repo.lastLog)
		require.NotNil(t, repo.lastLog.SalesPricingVersion)
		require.Equal(t, string(SalesPricingVersionV2), *repo.lastLog.SalesPricingVersion)
		wantTotal := 1000*1.5e-6 + 500*6e-6
		require.InDelta(t, wantTotal, repo.lastLog.TotalCost, 1e-12)
		require.InDelta(t, wantTotal*1.5, repo.lastLog.ActualCost, 1e-12)
	})

	t.Run("case E: Sales Pricing V2 with metadata-only group rule preserves zero cost for OpenCode Claude", func(t *testing.T) {
		groupID := int64(9805)
		group := &Group{
			ID:             groupID,
			Platform:       PlatformOpenCodeGo,
			RateMultiplier: 1.5,
			ModelPricing: map[string]GroupModelPricing{
				claudeModel: {
					ReasoningEffortMultipliers: map[string]string{"high": "1.5"},
				},
			},
		}
		gw, repo := newSalesPricingOpenCodeGateway(t, SalesPricingVersionV2, group, nil)
		account := &Account{ID: 9815, Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey}
		apiKey := &APIKey{ID: 9825, GroupID: &groupID, Group: group}
		err := gw.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
			Result: &OpenAIForwardResult{
				RequestID:     "req-opencode-v2-group-metadata-only",
				Model:         claudeModel,
				UpstreamModel: claudeModel,
				Usage:         OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
			},
			APIKey:  apiKey,
			User:    &User{ID: 9835},
			Account: account,
			ChannelUsageFields: ChannelUsageFields{
				OriginalModel: claudeModel,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, repo.lastLog)
		require.Zero(t, repo.lastLog.TotalCost)
		require.Zero(t, repo.lastLog.ActualCost)
	})
}

func TestResolveOpenAIChannelPricing_MetadataOnlyGroupDoesNotPreemptImageBilling(t *testing.T) {
	const model = "gpt-5.4"
	groupID := int64(9850)
	imgPrice1K := 0.05
	group := &Group{
		ID:             groupID,
		Platform:       PlatformOpenAI,
		RateMultiplier: 1.2,
		ImagePrice1K:   &imgPrice1K,
		ModelPricing: map[string]GroupModelPricing{
			model: {
				// Metadata-only override: no price fields, only reasoning effort multiplier.
				ReasoningEffortMultipliers: map[string]string{"high": "1.5"},
			},
		},
	}

	repo := &openAIRecordUsageLogRepoStub{inserted: true}
	gw := newCompositeBillableUsageService(t, repo, group)
	gw.settingService = NewSettingService(&salesPricingSettingRepoStub{values: map[string]string{
		SettingKeySalesPricingResolverEnabled: "true",
		SettingKeySalesPricingVersion:         string(SalesPricingVersionLegacy),
	}}, nil)

	apiKey := &APIKey{ID: 9851, GroupID: &groupID, Group: group}

	// 1. Metadata-only group rule must not be treated as explicit channel/group pricing.
	require.Nil(t, gw.resolveOpenAIChannelPricing(context.Background(), model, apiKey))

	// 2. Non-image-endpoint request producing images must still bill per-image price,
	//    not be preempted into token billing by the metadata-only PricingSourceMixed entry.
	account := &Account{ID: 9852, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	err := gw.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result: &OpenAIForwardResult{
			RequestID:     "req-metadata-only-image-billing",
			Model:         model,
			UpstreamModel: model,
			ImageCount:    2,
			ImageSize:     "1K",
			ImageEndpoint: false,
			Usage:         OpenAIUsage{InputTokens: 1000, OutputTokens: 500},
		},
		APIKey:  apiKey,
		User:    &User{ID: 9853},
		Account: account,
		ChannelUsageFields: ChannelUsageFields{
			OriginalModel: model,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, repo.lastLog)
	wantImageTotal := 2 * imgPrice1K // 0.10 (vs token cost 0.002 if wrongly preempted)
	require.InDelta(t, wantImageTotal, repo.lastLog.TotalCost, 1e-12)
	require.InDelta(t, wantImageTotal*1.2, repo.lastLog.ActualCost, 1e-12)
}
