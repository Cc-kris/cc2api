package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V02-T19 / V02-AC46：采样锁定模型（sonnet-5-5、haiku-5-5）temperature 和 top_p
// 同时出现会被上游 400。上游 d56f5e787、c4bdc4847 的做法是：OAuth 伪装只传 top_p 时
// 不补 temperature；本地另外在出站前把同时出现的两项收成一项。
// 上游 gateway_request_haiku55_test.go 测的是 validateClaude55Request（effort 目录随 V05），
// 这里按 CCAI 的实现改写为出站 body 断言。

func TestStripClaudeSamplingConflict(t *testing.T) {
	const both = `{"model":"m","temperature":1,"top_p":0.99,"messages":[]}`
	cases := []struct {
		name      string
		model     string
		body      string
		wantTemp  bool
		wantTopP  bool
		unchanged bool
	}{
		{name: "sonnet 5.5 both → keep temperature", model: "claude-sonnet-5-5", body: both, wantTemp: true},
		{name: "haiku 5.5 both → keep temperature", model: "claude-haiku-5-5", body: both, wantTemp: true},
		{name: "bedrock sonnet 5.5 id", model: "global.anthropic.claude-sonnet-5-5", body: both, wantTemp: true},
		{name: "openrouter dotted haiku", model: "anthropic/claude-haiku-5.5", body: both, wantTemp: true},
		{name: "sonnet 5.5 tier alias", model: "claude-sonnet-5-5-thinking", body: both, wantTemp: true},
		{name: "only top_p untouched", model: "claude-haiku-5-5", body: `{"top_p":0.99}`, wantTopP: true, unchanged: true},
		{name: "only temperature untouched", model: "claude-sonnet-5-5", body: `{"temperature":1}`, wantTemp: true, unchanged: true},
		{name: "opus 5.5 not sampling locked", model: "claude-opus-5-5", body: both, wantTemp: true, wantTopP: true, unchanged: true},
		{name: "sonnet 4.6 untouched", model: "claude-sonnet-4-6", body: both, wantTemp: true, wantTopP: true, unchanged: true},
		{name: "sonnet 5 untouched", model: "claude-sonnet-5", body: both, wantTemp: true, wantTopP: true, unchanged: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := StripClaudeSamplingConflict([]byte(tc.body), tc.model)
			require.Equal(t, tc.wantTemp, gjson.GetBytes(got, "temperature").Exists(), "temperature")
			require.Equal(t, tc.wantTopP, gjson.GetBytes(got, "top_p").Exists(), "top_p")
			if tc.unchanged {
				require.Equal(t, tc.body, string(got))
			}
		})
	}
}

func TestNormalizeClaudeOAuthRequestBody_SamplingLockedModels(t *testing.T) {
	opts := claudeOAuthNormalizeOptions{}
	cases := []struct {
		name     string
		model    string
		body     string
		wantTemp bool
		wantTopP bool
	}{
		// 只传 top_p：不能再补 temperature（否则网关自己制造 400）
		{name: "haiku 5.5 top_p only", model: "claude-haiku-5-5", body: `{"model":"claude-haiku-5-5","top_p":0.99,"messages":[]}`, wantTopP: true},
		{name: "sonnet 5.5 top_p only", model: "claude-sonnet-5-5", body: `{"model":"claude-sonnet-5-5","top_p":0.99,"messages":[]}`, wantTopP: true},
		// 两个都传：出站只留 temperature
		{name: "haiku 5.5 both", model: "claude-haiku-5-5", body: `{"model":"claude-haiku-5-5","temperature":1,"top_p":0.99,"messages":[]}`, wantTemp: true},
		{name: "sonnet 5.5 both", model: "claude-sonnet-5-5", body: `{"model":"claude-sonnet-5-5","temperature":1,"top_p":0.99,"messages":[]}`, wantTemp: true},
		// 都不传：仍按 CLI 习惯补 temperature=1
		{name: "sonnet 5.5 neither", model: "claude-sonnet-5-5", body: `{"model":"claude-sonnet-5-5","messages":[]}`, wantTemp: true},
		// opus-5-5 不补 temperature（上游 c4c2e6607）
		{name: "opus 5.5 neither", model: "claude-opus-5-5", body: `{"model":"claude-opus-5-5","messages":[]}`},
		// 其他模型行为不变
		{name: "sonnet 4.6 top_p only still gets temperature", model: "claude-sonnet-4-6", body: `{"model":"claude-sonnet-4-6","top_p":0.9,"messages":[]}`, wantTemp: true, wantTopP: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := normalizeClaudeOAuthRequestBody([]byte(tc.body), tc.model, opts)
			require.Equal(t, tc.wantTemp, gjson.GetBytes(got, "temperature").Exists(), "temperature in %s", got)
			require.Equal(t, tc.wantTopP, gjson.GetBytes(got, "top_p").Exists(), "top_p in %s", got)
			if tc.wantTemp {
				require.False(t, gjson.GetBytes(got, "top_p").Exists() && isClaudeSamplingLockedModel(tc.model),
					"sampling-locked model must not carry both params: %s", got)
			}
		})
	}
}

func TestStripClaudeSamplingConflict_BedrockBody(t *testing.T) {
	input := []byte(`{"model":"claude-sonnet-5-5","max_tokens":64,"temperature":1,"top_p":0.99,"messages":[{"role":"user","content":"hi"}]}`)
	prepared, err := PrepareBedrockRequestBodyWithTokens(input, "global.anthropic.claude-sonnet-5-5", nil, false)
	require.NoError(t, err)
	got := StripClaudeSamplingConflict(prepared, "global.anthropic.claude-sonnet-5-5")
	require.True(t, gjson.GetBytes(got, "temperature").Exists())
	require.False(t, gjson.GetBytes(got, "top_p").Exists())
}

// validateNativeAnthropicIngress mirrors gateway_handler.go ingress order:
// ParseGatewayRequest runs first, followed immediately by ValidateHaiku55Sampling,
// BEFORE any outbound StripClaudeSamplingConflict or OAuth normalization runs.
func validateNativeAnthropicIngress(body []byte) (*ParsedRequest, error) {
	parsed, err := ParseGatewayRequest(body, domain.PlatformAnthropic)
	if err != nil {
		return nil, err
	}
	if err := ValidateHaiku55Sampling(parsed.Body, parsed.Model); err != nil {
		return nil, err
	}
	return parsed, nil
}

func TestHaiku55StrictSamplingMatrix(t *testing.T) {
	cases := []struct {
		name    string
		extra   string
		wantErr string
	}{
		{name: "top_p=0.99 passes", extra: `,"top_p":0.99`},
		{name: "top_p=0.995 rejected", extra: `,"top_p":0.995`, wantErr: "top_p"},
		{name: "top_p=1 rejected", extra: `,"top_p":1`, wantErr: "top_p"},
		{name: "string top_p rejected", extra: `,"top_p":"0.99"`, wantErr: "top_p"},
		{name: "top_p=0.5 rejected", extra: `,"top_p":0.5`, wantErr: "top_p"},
		{name: "temperature=1 passes", extra: `,"temperature":1`},
		{name: "temperature=0.7 rejected", extra: `,"temperature":0.7`, wantErr: "temperature"},
		{name: "temperature and top_p together rejected", extra: `,"temperature":1,"top_p":0.99`, wantErr: "together"},
		{name: "between_tools rejected with Haiku error", extra: `,"thinking":{"type":"between_tools"}`, wantErr: "claude-haiku-5-5 requires adaptive thinking; thinking.type=between_tools is unsupported"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := []byte(`{"model":"claude-haiku-5-5","messages":[]` + tc.extra + `}`)
			_, parseErr := ParseGatewayRequest(body, domain.PlatformAnthropic)
			directErr := ValidateHaiku55Request(body, "claude-haiku-5-5")
			_, ingressErr := validateNativeAnthropicIngress(body)
			if tc.wantErr == "" {
				require.NoError(t, parseErr)
				require.NoError(t, directErr)
				require.NoError(t, ingressErr)
			} else {
				require.ErrorContains(t, parseErr, tc.wantErr)
				require.ErrorContains(t, directErr, tc.wantErr)
				require.ErrorContains(t, ingressErr, tc.wantErr)
			}
		})
	}
}

func TestHaiku55SamplingOrderBoundary_StripConflictDoesNotBypassIngressValidation(t *testing.T) {
	// Native Anthropic ingress (ParseGatewayRequest -> ValidateHaiku55Sampling)
	// must reject invalid or conflicting Haiku 5.5 sampling before outbound
	// StripClaudeSamplingConflict runs.
	rejectedBodies := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "both temperature=1 and top_p=0.99 rejected before conflict strip",
			body:    `{"model":"claude-haiku-5-5","temperature":1,"top_p":0.99,"messages":[]}`,
			wantErr: "together",
		},
		{
			name:    "both with invalid temperature rejected",
			body:    `{"model":"claude-haiku-5-5","temperature":0.7,"top_p":0.99,"messages":[]}`,
			wantErr: "together",
		},
		{
			name:    "both with invalid top_p=0.995 rejected",
			body:    `{"model":"claude-haiku-5-5","temperature":1,"top_p":0.995,"messages":[]}`,
			wantErr: "together",
		},
		{
			name:    "top_p=0.995 alone rejected at ingress",
			body:    `{"model":"claude-haiku-5-5","top_p":0.995,"messages":[]}`,
			wantErr: "top_p",
		},
		{
			name:    "top_p=1 alone rejected at ingress",
			body:    `{"model":"claude-haiku-5-5","top_p":1,"messages":[]}`,
			wantErr: "top_p",
		},
		{
			name:    "string top_p rejected at ingress",
			body:    `{"model":"claude-haiku-5-5","top_p":"0.99","messages":[]}`,
			wantErr: "top_p",
		},
	}

	for _, tc := range rejectedBodies {
		t.Run(tc.name, func(t *testing.T) {
			_, parseErr := ParseGatewayRequest([]byte(tc.body), domain.PlatformAnthropic)
			require.ErrorContains(t, parseErr, tc.wantErr)
			_, ingressErr := validateNativeAnthropicIngress([]byte(tc.body))
			require.ErrorContains(t, ingressErr, tc.wantErr)
		})
	}

	// Prove why order matters: if StripClaudeSamplingConflict were mistakenly
	// called prior to ingress validation, top_p would be dropped and validation
	// would silently accept a conflicting Haiku 5.5 request.
	conflictBody := []byte(`{"model":"claude-haiku-5-5","temperature":1,"top_p":0.99,"messages":[]}`)
	stripped := StripClaudeSamplingConflict(conflictBody, "claude-haiku-5-5")
	require.True(t, gjson.GetBytes(stripped, "temperature").Exists())
	require.False(t, gjson.GetBytes(stripped, "top_p").Exists())
	require.NoError(t, ValidateHaiku55Sampling(stripped, "claude-haiku-5-5"))

	// Valid Haiku 5.5 request with top_p=0.99 only passes ingress and OAuth
	// normalization does NOT inject temperature (gateway_service.go:1394).
	validTopPBody := []byte(`{"model":"claude-haiku-5-5","top_p":0.99,"messages":[]}`)
	parsed, err := validateNativeAnthropicIngress(validTopPBody)
	require.NoError(t, err)
	oauthOut, _ := normalizeClaudeOAuthRequestBody(parsed.Body, parsed.Model, claudeOAuthNormalizeOptions{})
	require.False(t, gjson.GetBytes(oauthOut, "temperature").Exists(), "OAuth normalization must not inject temperature when only top_p is sent")
	require.Equal(t, 0.99, gjson.GetBytes(oauthOut, "top_p").Float())
}

func TestHaiku55VsSonnet55SamplingRangeAndOAuthPreserved(t *testing.T) {
	for _, topP := range []string{"0.99", "0.995", "1"} {
		t.Run("top_p="+topP, func(t *testing.T) {
			body := []byte(`{"model":"claude-sonnet-5-5","top_p":` + topP + `,"messages":[]}`)
			require.NoError(t, ValidateHaiku55Request(body, "claude-sonnet-5-5"))
			parsed, err := validateNativeAnthropicIngress(body)
			require.NoError(t, err)
			oauthOut, _ := normalizeClaudeOAuthRequestBody(parsed.Body, parsed.Model, claudeOAuthNormalizeOptions{})
			require.False(t, gjson.GetBytes(oauthOut, "temperature").Exists(), "OAuth normalization must not inject temperature for sonnet-5-5 when only top_p is sent")
			require.True(t, gjson.GetBytes(oauthOut, "top_p").Exists())
		})
	}
}
