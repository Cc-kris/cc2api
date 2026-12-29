//go:build unit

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

	// PayG, non-allowlisted hosts (including api.minimax.com), relays, spoofed hosts, non-HTTPS, and arbitrary paths must be rejected.
	require.Empty(t, (&Account{Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"account_mode": AccountModePayG}}).GetCodingPlanProvider())
	for _, raw := range []string{
		"https://api.minimax.com/v1",
		"https://api.minimax.com/anthropic",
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

func TestMiniMaxAnthropicAPIKeyPassthroughRewritesThinkingEnabledOnlyForMiniMax(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const okResp = `{"id":"msg_pt","type":"message","role":"assistant","model":"MiniMax-M3","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5}}`

	for _, tc := range []struct {
		name          string
		model         string
		body          string
		wantThinking  string
		wantUnchanged bool
	}{
		{
			name:         "minimax m3 enabled rewritten to adaptive while preserving other fields",
			model:        "MiniMax-M3",
			body:         `{"model":"MiniMax-M3","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":4096},"custom_passthrough_field":"keep-me","messages":[{"role":"user","content":"hi"}]}`,
			wantThinking: "adaptive",
		},
		{
			name:          "minimax m3 disabled left unchanged",
			model:         "MiniMax-M3",
			body:          `{"model":"MiniMax-M3","max_tokens":1024,"thinking":{"type":"disabled"},"custom_passthrough_field":"keep-me","messages":[{"role":"user","content":"hi"}]}`,
			wantThinking:  "disabled",
			wantUnchanged: true,
		},
		{
			name:          "claude sonnet enabled left unchanged",
			model:         "claude-sonnet-4-5",
			body:          `{"model":"claude-sonnet-4-5","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":4096},"custom_passthrough_field":"keep-me","messages":[{"role":"user","content":"hi"}]}`,
			wantThinking:  "enabled",
			wantUnchanged: true,
		},
		{
			name:          "deepseek v4-pro enabled left unchanged",
			model:         "deepseek-v4-pro",
			body:          `{"model":"deepseek-v4-pro","max_tokens":1024,"thinking":{"type":"enabled","budget_tokens":4096},"custom_passthrough_field":"keep-me","messages":[{"role":"user","content":"hi"}]}`,
			wantThinking:  "enabled",
			wantUnchanged: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["base_url"] = "https://api.minimaxi.com/anthropic"
			account.Credentials["api_key"] = "mm-passthrough-key"
			account.Extra["anthropic_passthrough"] = true

			upstream := &minimaxCaptureUpstream{response: okResp}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			svc := &GatewayService{cfg: cfg, httpUpstream: upstream, rateLimitService: &RateLimitService{cfg: cfg}}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			parsed, err := ParseGatewayRequest([]byte(tc.body), PlatformAnthropic)
			require.NoError(t, err)
			res, err := svc.Forward(c.Request.Context(), c, account, parsed)
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Equal(t, tc.wantThinking, gjson.GetBytes(upstream.lastBody, "thinking.type").String())
			require.Equal(t, "keep-me", gjson.GetBytes(upstream.lastBody, "custom_passthrough_field").String())
			if tc.wantUnchanged {
				require.Equal(t, tc.body, string(upstream.lastBody))
			} else {
				require.Equal(t, int64(4096), gjson.GetBytes(upstream.lastBody, "thinking.budget_tokens").Int())
			}
		})
	}
}

func TestMiniMaxOpenAICompatPassthroughRewritesThinkingEnabledOnlyForMiniMax(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const responsesOK = `{"id":"resp_mm_pt","object":"response","status":"completed","model":"MiniMax-M3","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`
	const chatOK = `{"id":"chatcmpl_mm_pt","object":"chat.completion","model":"MiniMax-M3","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`

	t.Run("forwardOpenAIPassthrough", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			model         string
			body          string
			wantThinking  string
			wantUnchanged bool
		}{
			{
				name:         "minimax m3 enabled rewritten to adaptive",
				model:        "MiniMax-M3",
				body:         `{"model":"MiniMax-M3","thinking":{"type":"enabled","budget_tokens":2048},"custom_tag":"preserve","input":"hi"}`,
				wantThinking: "adaptive",
			},
			{
				name:          "deepseek v4-pro enabled untouched",
				model:         "deepseek-v4-pro",
				body:          `{"model":"deepseek-v4-pro","thinking":{"type":"enabled","budget_tokens":2048},"custom_tag":"preserve","input":"hi"}`,
				wantThinking:  "enabled",
				wantUnchanged: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				upstream := &minimaxCaptureUpstream{response: responsesOK}
				cfg := &config.Config{}
				cfg.Security.URLAllowlist.Enabled = false
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
				account := &Account{
					ID:       62,
					Platform: PlatformMiniMax,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":  "mm-key",
						"base_url": "https://api.minimaxi.com/v1",
					},
					Extra: map[string]any{"openai_passthrough": true},
				}

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

				res, err := svc.forwardOpenAIPassthrough(context.Background(), c, account, []byte(tc.body), tc.model, nil, false, time.Now())
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, tc.wantThinking, gjson.GetBytes(upstream.lastBody, "thinking.type").String())
				require.Equal(t, "preserve", gjson.GetBytes(upstream.lastBody, "custom_tag").String())
				if tc.wantUnchanged {
					require.Equal(t, tc.body, string(upstream.lastBody))
				}
			})
		}
	})

	t.Run("forwardAsRawChatCompletions", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			body          string
			wantThinking  string
			wantUnchanged bool
		}{
			{
				name:         "minimax m2.7 enabled rewritten to adaptive",
				body:         `{"model":"MiniMax-M2.7","thinking":{"type":"enabled","budget_tokens":2048},"custom_tag":"preserve","messages":[{"role":"user","content":"hi"}]}`,
				wantThinking: "adaptive",
			},
			{
				name:          "glm-5.1 enabled untouched",
				body:          `{"model":"glm-5.1","thinking":{"type":"enabled","budget_tokens":2048},"custom_tag":"preserve","messages":[{"role":"user","content":"hi"}]}`,
				wantThinking:  "enabled",
				wantUnchanged: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				upstream := &minimaxCaptureUpstream{response: chatOK}
				cfg := &config.Config{}
				cfg.Security.URLAllowlist.Enabled = false
				svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
				account := &Account{
					ID:       63,
					Platform: PlatformMiniMax,
					Type:     AccountTypeAPIKey,
					Credentials: map[string]any{
						"api_key":  "mm-key",
						"base_url": "https://api.minimaxi.com/v1",
					},
				}

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

				res, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, []byte(tc.body), "")
				require.NoError(t, err)
				require.NotNil(t, res)
				require.Equal(t, tc.wantThinking, gjson.GetBytes(upstream.lastBody, "thinking.type").String())
				require.Equal(t, "preserve", gjson.GetBytes(upstream.lastBody, "custom_tag").String())
				if tc.wantUnchanged {
					require.Equal(t, tc.body, string(upstream.lastBody))
				}
			})
		}
	})
}

type minimaxSequenceResponse struct {
	statusCode int
	body       string
}

type minimaxSequenceUpstream struct {
	responses []minimaxSequenceResponse
	bodies    [][]byte
}

func (u *minimaxSequenceUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.DoWithTLS(req, "", 0, 1, nil)
}

func (u *minimaxSequenceUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	var raw []byte
	if req.Body != nil {
		raw, _ = io.ReadAll(req.Body)
	}
	idx := len(u.bodies)
	u.bodies = append(u.bodies, raw)
	resp := minimaxSequenceResponse{statusCode: http.StatusInternalServerError, body: `{"error":{"message":"unexpected extra attempt"}}`}
	if idx < len(u.responses) {
		resp = u.responses[idx]
	}
	return &http.Response{
		StatusCode: resp.statusCode,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(resp.body)),
	}, nil
}

func TestMiniMaxOpenAIPassthroughCompactFallbackRewritesThinkingPerAttempt(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, tc := range []struct {
		name               string
		reqModel           string
		fallbackModel      string
		wantFirstThinking  string
		wantSecondThinking string
	}{
		{
			name:               "non-minimax to minimax fallback rewrites retry thinking to adaptive",
			reqModel:           "gpt-5.4",
			fallbackModel:      "MiniMax-M3",
			wantFirstThinking:  "enabled",
			wantSecondThinking: "adaptive",
		},
		{
			name:               "minimax to non-minimax fallback preserves original enabled thinking",
			reqModel:           "MiniMax-M3",
			fallbackModel:      "gpt-5.4",
			wantFirstThinking:  "adaptive",
			wantSecondThinking: "enabled",
		},
		{
			name:               "minimax to deepseek passback fallback preserves original enabled thinking",
			reqModel:           "MiniMax-M3",
			fallbackModel:      "deepseek-v4-pro",
			wantFirstThinking:  "adaptive",
			wantSecondThinking: "enabled",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &minimaxSequenceUpstream{
				responses: []minimaxSequenceResponse{
					{
						statusCode: http.StatusBadRequest,
						body:       `{"error":{"code":"model_not_found","message":"The model ` + tc.reqModel + ` does not exist"}}`,
					},
					{
						statusCode: http.StatusOK,
						body:       `{"id":"resp_mm_compact_fb","object":"response","status":"completed","model":"` + tc.fallbackModel + `","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`,
					},
				},
			}
			cfg := &config.Config{}
			cfg.Security.URLAllowlist.Enabled = false
			svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
			account := &Account{
				ID:       64,
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":  "openai-key",
					"base_url": "https://api.openai.com/v1",
					"compact_model_mapping": map[string]any{
						tc.reqModel: tc.fallbackModel,
					},
				},
				Extra: map[string]any{"openai_passthrough": true},
			}

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)

			reqBody := []byte(`{"model":"` + tc.reqModel + `","thinking":{"type":"enabled","budget_tokens":2048},"custom_tag":"preserve","input":[{"type":"compaction_trigger"}]}`)
			res, err := svc.forwardOpenAIPassthrough(context.Background(), c, account, reqBody, tc.reqModel, nil, false, time.Now())
			require.NoError(t, err)
			require.NotNil(t, res)
			require.Len(t, upstream.bodies, 2)

			require.Equal(t, tc.reqModel, gjson.GetBytes(upstream.bodies[0], "model").String())
			require.Equal(t, tc.wantFirstThinking, gjson.GetBytes(upstream.bodies[0], "thinking.type").String())
			require.Equal(t, int64(2048), gjson.GetBytes(upstream.bodies[0], "thinking.budget_tokens").Int())
			require.Equal(t, "preserve", gjson.GetBytes(upstream.bodies[0], "custom_tag").String())

			require.Equal(t, tc.fallbackModel, gjson.GetBytes(upstream.bodies[1], "model").String())
			require.Equal(t, tc.wantSecondThinking, gjson.GetBytes(upstream.bodies[1], "thinking.type").String())
			require.Equal(t, int64(2048), gjson.GetBytes(upstream.bodies[1], "thinking.budget_tokens").Int())
			require.Equal(t, "preserve", gjson.GetBytes(upstream.bodies[1], "custom_tag").String())
		})
	}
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

func TestAccountTestService_MiniMaxEmptyModelUsesProfileDefault(t *testing.T) {
	account := &Account{
		ID:          92,
		Name:        "minimax-test",
		Platform:    PlatformMiniMax,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Concurrency: 1,
		Credentials: map[string]any{"api_key": "mm-test-key"},
	}
	svc, upstream := newProviderAccountTestService(account, providerChatSSEResponse())
	c, recorder := newTestContext()

	err := svc.TestAccountConnection(c, account.ID, "", "hi", AccountTestModeDefault)

	require.NoError(t, err)
	require.Len(t, upstream.requests, 1)
	require.Equal(t, "https://api.minimaxi.com/v1/chat/completions", upstream.requests[0].URL.String())
	require.Equal(t, DefaultMiniMaxTestModel, gjson.GetBytes(upstream.lastBody, "model").String())
	require.Contains(t, recorder.Body.String(), `"type":"test_complete"`)
}
