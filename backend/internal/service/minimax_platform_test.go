package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestMiniMaxAccountHelpersAndCodingPlanURLs(t *testing.T) {
	t.Parallel()

	require.True(t, (&Account{Platform: PlatformMiniMax}).IsMiniMax())
	require.False(t, (&Account{Platform: PlatformKimi}).IsMiniMax())
	require.False(t, (*Account)(nil).IsMiniMax())

	// Official CN & intl hosts and paths recognized for Coding Plan.
	for _, tc := range []struct {
		name    string
		baseURL string
		wantURL string
	}{
		{"default cn", "", "https://api.minimaxi.com/v1/api/openplatform/coding_plan/remains"},
		{"explicit cn v1", "https://api.minimaxi.com/v1", "https://api.minimaxi.com/v1/api/openplatform/coding_plan/remains"},
		{"explicit cn anthropic", "https://api.minimaxi.com/anthropic", "https://api.minimaxi.com/v1/api/openplatform/coding_plan/remains"},
		{"explicit minimax.com v1", "https://api.minimax.com/v1", "https://api.minimaxi.com/v1/api/openplatform/coding_plan/remains"},
		{"explicit intl v1", "https://api.minimax.io/v1", "https://api.minimax.io/v1/api/openplatform/coding_plan/remains"},
		{"explicit intl anthropic", "https://api.minimax.io/anthropic/", "https://api.minimax.io/v1/api/openplatform/coding_plan/remains"},
		{"explicit intl port 443", "https://api.minimax.io:443/v1", "https://api.minimax.io/v1/api/openplatform/coding_plan/remains"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds := map[string]any{"account_mode": AccountModeCoding}
			if tc.baseURL != "" {
				creds["base_url"] = tc.baseURL
			}
			account := &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: creds}
			require.Equal(t, PlatformMiniMax, account.GetCodingPlanProvider())
			require.Equal(t, tc.wantURL, minimaxQuotaURL(account.codingPlanBaseURL()))
		})
	}

	// PayG, relays, spoofed hosts, non-HTTPS, and arbitrary paths must be rejected.
	require.Empty(t, (&Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModePayG}}).GetCodingPlanProvider())
	for _, raw := range []string{
		"https://relay.example.com/v1",
		"https://api.minimaxi.com.attacker.example/v1",
		"https://api.minimax.io.attacker.example/v1",
		"http://api.minimaxi.com/v1",
		"https://user:pass@api.minimaxi.com/v1",
		"https://api.minimaxi.com/v1?x=1",
		"https://api.minimaxi.com/v1#frag",
		"https://api.minimaxi.com/other/path",
	} {
		account := &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"account_mode": AccountModeCoding,
			"base_url":     raw,
		}}
		require.Empty(t, account.GetCodingPlanProvider(), raw)
		require.Empty(t, minimaxQuotaURL(raw), raw)
	}
}

func TestParseMiniMaxUsageTiers(t *testing.T) {
	t.Parallel()

	endMs := int64(1_700_000_000_000)
	weeklyEndMs := endMs + 7*24*60*60*1000
	body := []byte(`{
		"base_resp": {"status_code": 0},
		"current_subscribe_title": "Max",
		"model_remains": [
			{"model_name": "video", "current_interval_remaining_percent": 10},
			{
				"model_name": "general",
				"current_interval_remaining_percent": 25,
				"end_time": 1700000000000,
				"current_weekly_status": 1,
				"current_weekly_remaining_percent": 40,
				"weekly_end_time": 1700604800000
			}
		]
	}`)
	tiers := parseCNCodingTiers(PlatformMiniMax, body)
	require.Len(t, tiers, 2)
	require.Equal(t, "5h", tiers[0].Window)
	require.InDelta(t, 75, tiers[0].UsedPercent, 1e-9)
	require.NotNil(t, tiers[0].ResetAt)
	require.Equal(t, time.UnixMilli(endMs).UTC(), *tiers[0].ResetAt)
	require.Equal(t, "weekly", tiers[1].Window)
	require.InDelta(t, 60, tiers[1].UsedPercent, 1e-9)
	require.NotNil(t, tiers[1].ResetAt)
	require.Equal(t, time.UnixMilli(weeklyEndMs).UTC(), *tiers[1].ResetAt)

	noWeekly := parseMiniMaxUsageTiers([]byte(`{
		"model_remains": [{
			"model_name": "general",
			"current_interval_remaining_percent": 80,
			"end_time": 1700000000,
			"current_weekly_status": 3,
			"current_weekly_remaining_percent": 10
		}]
	}`))
	require.Len(t, noWeekly, 1)
	require.Equal(t, "5h", noWeekly[0].Window)
	require.InDelta(t, 20, noWeekly[0].UsedPercent, 1e-9)
	require.NotNil(t, noWeekly[0].ResetAt)
	require.Equal(t, time.Unix(1_700_000_000, 0).UTC(), *noWeekly[0].ResetAt)

	require.Nil(t, parseMiniMaxUsageTiers([]byte(`{"model_remains":[{"model_name":"video","current_interval_remaining_percent":5}]}`)))
}

func TestMiniMaxQuotaFetcherAndPayGBalanceRejection(t *testing.T) {
	t.Parallel()

	t.Run("official cn and intl coding endpoints", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			baseURL string
			wantURL string
		}{
			{"cn default", "", "https://api.minimaxi.com/v1/api/openplatform/coding_plan/remains"},
			{"intl anthropic", "https://api.minimax.io/anthropic", "https://api.minimax.io/v1/api/openplatform/coding_plan/remains"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				transport := &t24QuotaTransport{body: `{"base_resp":{"status_code":0},"model_remains":[{"model_name":"general","current_interval_remaining_percent":35,"end_time":1700000000000}]}`}
				cfg := &config.Config{}
				cfg.Security.URLAllowlist.Enabled = true
				cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.minimaxi.com", "api.minimax.io"}
				creds := map[string]any{"account_mode": AccountModeCoding, "api_key": "mm-key"}
				if tc.baseURL != "" {
					creds["base_url"] = tc.baseURL
				}
				account := &Account{ID: 41, Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: creds}
				snap, err := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil).FetchQuota(context.Background(), account)
				require.NoError(t, err)
				require.Equal(t, tc.wantURL, transport.request.URL.String())
				require.Equal(t, "Bearer mm-key", transport.request.Header.Get("Authorization"))
				require.Equal(t, "application/json", transport.request.Header.Get("Content-Type"))
				require.Equal(t, "en-US,en", transport.request.Header.Get("Accept-Language"))
				require.Len(t, snap.Tiers, 1)
				require.Equal(t, "5h", snap.Tiers[0].Window)
				require.InDelta(t, 65, snap.Tiers[0].UsedPercent, 1e-9)
			})
		}
	})

	t.Run("rejects minimax base_resp business error", func(t *testing.T) {
		transport := &t24QuotaTransport{body: `{"base_resp":{"status_code":1004,"status_msg":"invalid api key"}}`}
		cfg := &config.Config{}
		account := &Account{ID: 42, Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"account_mode": AccountModeCoding,
			"api_key":      "mm-key",
		}}
		_, err := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil).FetchQuota(context.Background(), account)
		require.ErrorContains(t, err, "minimax quota API error (1004): invalid api key")
	})

	t.Run("ssrf allowlist blocks unlisted intl host", func(t *testing.T) {
		transport := &t24QuotaTransport{body: `{}`}
		cfg := &config.Config{}
		cfg.Security.URLAllowlist.Enabled = true
		cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.minimaxi.com"}
		account := &Account{ID: 43, Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"account_mode": AccountModeCoding,
			"base_url":     "https://api.minimax.io/v1",
			"api_key":      "mm-key",
		}}
		_, err := NewHTTPCNProviderQuotaFetcher(transport, cfg, nil).FetchQuota(context.Background(), account)
		require.Equal(t, http.StatusForbidden, infraerrors.Code(err))
		require.Equal(t, cnQuotaURLRejected, infraerrors.Reason(err))
		require.Nil(t, transport.request)
	})

	t.Run("payg balance monitor query rejected", func(t *testing.T) {
		quota := NewCNProviderQuotaService(nil, nil)
		balanceSvc := NewCNProviderBalanceService(quota)
		payg := &Account{ID: 44, Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModePayG}}
		_, err := balanceSvc.QueryBalanceForAccount(context.Background(), payg)
		require.ErrorIs(t, err, ErrChannelMonitorAccountNotSupportable)
	})
}

func TestMiniMaxDetectModelPlatformAndConcretePlatform(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		model    string
		platform string
		ok       bool
	}{
		{"MiniMax-M3", PlatformMiniMax, true},
		{"minimax-m2.7", PlatformMiniMax, true},
		{"minimax/MiniMax-M2.5", PlatformMiniMax, true},
		{"abab5.5-chat", PlatformMiniMax, true},
		{"abab6.5-chat", PlatformMiniMax, true},
		{"abab7-chat-preview", PlatformMiniMax, true},
		{"abab-other", "", false},
	} {
		platform, ok := DetectModelPlatform(tc.model)
		require.Equal(t, tc.ok, ok, tc.model)
		require.Equal(t, tc.platform, platform, tc.model)
	}
	require.True(t, isConcreteRequestPlatform(PlatformMiniMax))
}

func TestMiniMaxNoCodexImageGenerationBridge(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{}
	cfg.Gateway.CodexImageGenerationBridgeEnabled = true
	svc := &OpenAIGatewayService{cfg: cfg}
	account := &Account{
		ID:       51,
		Platform: PlatformMiniMax,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			featureKeyCodexImageGenerationBridge: true,
		},
	}
	groupID := int64(9)
	apiKey := &APIKey{GroupID: &groupID, Group: &Group{ID: groupID, Platform: PlatformMiniMax}}
	require.False(t, svc.isCodexImageGenerationBridgeEnabled(context.Background(), account, apiKey))
}

func TestMiniMaxResponsesBridgeAndCredentialValidation(t *testing.T) {
	t.Parallel()

	defaultAcct := &Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "k"}}
	require.True(t, shouldForwardOpenAIResponsesViaRawChatCompletions(defaultAcct))

	nativeResponsesAcct := &Account{
		Platform: PlatformMiniMax,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "k",
			"api_protocol": OpenAIAPIProtocolResponses,
			"api_base_urls": map[string]any{
				OpenAIAPIProtocolResponses: "https://api.minimaxi.com/v1",
			},
		},
	}
	require.True(t, nativeResponsesAcct.UsesNativeResponsesForDomesticProvider())
	require.False(t, shouldForwardOpenAIResponsesViaRawChatCompletions(nativeResponsesAcct))
	require.NoError(t, ValidateDomesticOpenAIAccountCredentials(PlatformMiniMax, AccountTypeAPIKey, nativeResponsesAcct.Credentials))
	require.Equal(t, "https://api.minimaxi.com/v1", nativeResponsesAcct.codingPlanBaseURL())
}

type minimaxCaptureUpstream struct {
	lastBody []byte
	response string
}

func (u *minimaxCaptureUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.DoWithTLS(req, "", 0, 1, nil)
}

func (u *minimaxCaptureUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	if req.Body != nil {
		u.lastBody, _ = io.ReadAll(req.Body)
	}
	body := u.response
	if body == "" {
		body = `{"id":"msg_mm","type":"message","role":"assistant","model":"MiniMax-M3","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":50}}`
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func TestMiniMaxNativeAnthropicForwardRewritesThinkingEnabledToAdaptive(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstream := &minimaxCaptureUpstream{}
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	svc := &OpenAIGatewayService{
		cfg:          cfg,
		httpUpstream: upstream,
	}
	account := &Account{
		ID:       61,
		Platform: PlatformMiniMax,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "mm-key",
			"api_protocol": OpenAIAPIProtocolAnthropic,
			"api_base_urls": map[string]any{
				OpenAIAPIProtocolAnthropic: "https://api.minimaxi.com/anthropic",
			},
		},
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	inBody := []byte(`{"model":"MiniMax-M3","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":4096},"messages":[{"role":"user","content":"hi"}]}`)
	res, err := svc.forwardAnthropicViaNativeMessages(context.Background(), c, account, inBody, "")
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, "adaptive", gjson.GetBytes(upstream.lastBody, "thinking.type").String())
	require.Equal(t, int64(4096), gjson.GetBytes(upstream.lastBody, "thinking.budget_tokens").Int())

	// Disabled thinking must stay disabled.
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	disabledBody := []byte(`{"model":"MiniMax-M3","max_tokens":1024,"thinking":{"type":"disabled"},"messages":[{"role":"user","content":"hi"}]}`)
	_, err = svc.forwardAnthropicViaNativeMessages(context.Background(), c2, account, disabledBody, "")
	require.NoError(t, err)
	require.Equal(t, "disabled", gjson.GetBytes(upstream.lastBody, "thinking.type").String())
}

type minimaxUsageLogCaptureRepo struct {
	UsageLogRepository
	created []*UsageLog
}

func (r *minimaxUsageLogCaptureRepo) Create(_ context.Context, log *UsageLog) (bool, error) {
	cp := *log
	r.created = append(r.created, &cp)
	return true, nil
}

func TestMiniMaxRecordUsageWritesFallbackCostAndFinanceFields(t *testing.T) {
	usageRepo := &minimaxUsageLogCaptureRepo{}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	billing := NewBillingService(cfg, nil) // nil pricingService -> exercises a4ce73391 fallback pricing
	groupID := int64(77)
	channelSvc := newTestChannelServiceForStats(t, &Channel{ID: 5, Status: StatusActive}, groupID, PlatformMiniMax)
	svc := &OpenAIGatewayService{
		cfg:             cfg,
		billingService:  billing,
		channelService:  channelSvc,
		usageLogRepo:    usageRepo,
		deferredService: &DeferredService{},
	}

	upstreamMult := decimal.RequireFromString("0.75")
	changeID := int64(501)
	profileID := int64(602)
	account := &Account{
		ID:                             88,
		Platform:                       PlatformMiniMax,
		Type:                           AccountTypeAPIKey,
		UpstreamCostMultiplier:         &upstreamMult,
		UpstreamCostMultiplierChangeID: &changeID,
		UpstreamCostMultiplierSource:   AccountFinanceMultiplierSourceUpstreamUsage,
		CurrentFinanceProfileID:        &profileID,
	}
	user := &User{ID: 12}
	apiKey := &APIKey{
		ID:      34,
		UserID:  12,
		GroupID: &groupID,
		Group: &Group{
			ID:             groupID,
			Platform:       PlatformMiniMax,
			RateMultiplier: 1.0,
		},
	}
	result := &OpenAIForwardResult{
		RequestID:     "req-minimax-1",
		Model:         "MiniMax-M3",
		BillingModel:  "MiniMax-M3",
		UpstreamModel: "MiniMax-M3",
		Usage: OpenAIUsage{
			InputTokens:          1_000_000,
			OutputTokens:         500_000,
			CacheReadInputTokens: 200_000,
		},
	}

	err := svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{
		Result:                 result,
		APIKey:                 apiKey,
		User:                   user,
		Account:                account,
		Subscription:           nil,
		UpstreamCostMultiplier: CloneDecimalSnapshot(account.UpstreamCostMultiplier),
	})
	require.NoError(t, err)
	require.Len(t, usageRepo.created, 1)

	logged := usageRepo.created[0]
	require.Equal(t, "MiniMax-M3", logged.Model)
	// actualInput = 800k * 0.60/1M = 0.48; cacheRead = 200k * 0.12/1M = 0.024; output = 500k * 2.40/1M = 1.20 => total = 1.704
	require.InDelta(t, 1.704, logged.TotalCost, 1e-6)
	require.NotNil(t, logged.AccountStatsCost)
	require.InDelta(t, 1.704, *logged.AccountStatsCost, 1e-6)
	require.NotNil(t, logged.UpstreamCostMultiplier)
	require.True(t, upstreamMult.Equal(*logged.UpstreamCostMultiplier))
	require.NotNil(t, logged.UpstreamMultiplierChangeID)
	require.Equal(t, changeID, *logged.UpstreamMultiplierChangeID)
	require.Equal(t, AccountFinanceMultiplierSourceUpstreamUsage, logged.UpstreamMultiplierSource)
	require.NotNil(t, logged.AccountFinanceProfileID)
	require.Equal(t, profileID, *logged.AccountFinanceProfileID)
}

func TestMiniMaxRateLimitReactiveSignals(t *testing.T) {
	t.Parallel()

	account := &Account{ID: 91, Platform: PlatformMiniMax, Type: AccountTypeAPIKey}
	require.True(t, isCNProviderQuotaExhausted403(account, nil, "usage limit reached"))
	require.True(t, cnProviderResponseIndicatesInsufficientBalance([]byte(`{"error":{"message":"insufficient balance"}}`)))
	require.True(t, isOllamaCloudUsagePlatform(PlatformMiniMax))
}
