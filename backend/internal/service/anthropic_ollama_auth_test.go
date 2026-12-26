//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

// TestOllamaCloudAnthropicAuthBaseURL mirrors the strict host check used by the
// usage fetcher, applied to the base URL the request actually targets.
func TestOllamaCloudAnthropicAuthBaseURL(t *testing.T) {
	cases := []struct {
		name string
		base string
		want bool
	}{
		{"bare host", "https://ollama.com", true},
		{"trailing slash", "https://ollama.com/", true},
		{"www host", "https://www.ollama.com", true},
		{"v1 path", "https://ollama.com/v1", true},
		{"v1 with slash", "https://www.ollama.com/v1/", true},
		{"look-alike host", "https://ollama.com.evil.example", false},
		{"plain http", "http://ollama.com", false},
		{"query string", "https://ollama.com/?x=1", false},
		{"fragment", "https://ollama.com/#x", false},
		{"userinfo", "https://user:pass@ollama.com", false},
		{"sub-path", "https://ollama.com/api", false},
		{"empty", "", false},
		{"anthropic default", "https://api.anthropic.com", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, isOllamaCloudAnthropicAuthBaseURL(tc.base))
		})
	}
}

// TestBuildUpstreamRequestAnthropicOllamaCloudUsesBearer covers AC98: an Ollama
// Cloud API key account targeting the official Anthropic-compatible endpoint must
// send Authorization: Bearer and must NOT send x-api-key. The decision keys off
// the resolved base URL, not account.Platform.
func TestBuildUpstreamRequestAnthropicOllamaCloudUsesBearer(t *testing.T) {
	// The key may be stored under an OpenAI-gateway platform group, so pick one
	// that IsOllamaCloudUsageAccount accepts but that is not PlatformOllama.
	account := &Account{
		ID:          9401,
		Name:        "ollama-cloud-under-openai",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "ollama-cloud-secret",
			"base_url": "https://ollama.com",
		},
	}
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-haiku-4-5","messages":[]}`)
	c, _ := newTestContext()

	req, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "ollama-cloud-secret")
	require.NoError(t, err)
	require.NotNil(t, req)
	require.Equal(t, "Bearer ollama-cloud-secret", getHeaderRaw(req.Header, "Authorization"))
	require.Empty(t, apiKeyHeaderValue(req.Header), "Ollama Cloud must not send x-api-key")
}

// TestBuildUpstreamRequestAnthropicNonOllamaKeepsAPIKey is the negative half: a
// normal Anthropic API-key account must keep x-api-key and never gain a Bearer.
func TestBuildUpstreamRequestAnthropicNonOllamaKeepsAPIKey(t *testing.T) {
	account := newAnthropicAPIKeyAccountForTest()
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-haiku-4-5","messages":[]}`)
	c, _ := newTestContext()

	req, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "upstream-anthropic-key")
	require.NoError(t, err)
	require.NotNil(t, req)
	require.Empty(t, getHeaderRaw(req.Header, "Authorization"), "plain Anthropic keys must not switch to Bearer")
	require.Equal(t, "upstream-anthropic-key", apiKeyHeaderValue(req.Header))
}

// TestBuildUpstreamRequestAnthropicOllamaCloudOAuthUnaffected guards the type
// guard: only API-key accounts take the Bearer branch.
func TestBuildUpstreamRequestAnthropicOllamaCloudOAuthUnaffected(t *testing.T) {
	account := &Account{
		ID:          9402,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token": "oauth-token",
			"base_url":     "https://ollama.com",
		},
	}
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-haiku-4-5","messages":[]}`)
	c, _ := newTestContext()

	req, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "oauth-token")
	require.NoError(t, err)
	require.NotNil(t, req)
	require.Empty(t, getHeaderRaw(req.Header, "Authorization"))
	require.Equal(t, "oauth-token", apiKeyHeaderValue(req.Header))
}

// apiKeyHeaderValue reads the upstream key header exactly as setHeaderRaw writes
// it. x-api-key is not in the wire-casing table, so it is stored under the exact
// lowercase key; getHeaderRaw's canonical fallback would not find it.
func apiKeyHeaderValue(h http.Header) string {
	if vals := h["x-api-key"]; len(vals) > 0 {
		return vals[0]
	}
	if vals := h["X-Api-Key"]; len(vals) > 0 {
		return vals[0]
	}
	return ""
}

// TestAnthropicWireBuildersUseBearerForOllamaCloud covers the other two Anthropic
// builders (Messages wire builder used by buildUpstreamRequest, and count_tokens).
// Both must switch to Bearer for an Ollama Cloud API key account.
func TestAnthropicWireBuildersUseBearerForOllamaCloud(t *testing.T) {
	account := &Account{
		ID:          9403,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "ollama-cloud-secret",
			"base_url": "https://ollama.com",
		},
	}
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-haiku-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	c := t25GatewayContext(t)

	msgReq, err := svc.buildUpstreamRequest(context.Background(), c, account, body, "ollama-cloud-secret", "apikey", "claude-haiku-4-5", false, false)
	require.NoError(t, err)
	require.Equal(t, "Bearer ollama-cloud-secret", getHeaderRaw(msgReq.Header, "authorization"))
	require.Empty(t, apiKeyHeaderValue(msgReq.Header))

	countReq, err := svc.buildCountTokensRequest(context.Background(), c, account, body, "ollama-cloud-secret", "apikey", "claude-haiku-4-5", false)
	require.NoError(t, err)
	require.Equal(t, "Bearer ollama-cloud-secret", getHeaderRaw(countReq.Header, "authorization"))
	require.Empty(t, apiKeyHeaderValue(countReq.Header))
}

// TestAnthropicWireBuildersCountTokensPassthroughOllamaCloudBearer covers the
// API-key passthrough count_tokens builder, which previously always wrote
// x-api-key. An Ollama Cloud key on the real target URL must send Bearer only.
func TestAnthropicWireBuildersCountTokensPassthroughOllamaCloudBearer(t *testing.T) {
	account := &Account{
		ID:          9404,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "ollama-cloud-secret",
			"base_url": "https://ollama.com",
		},
	}
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-haiku-4-5","messages":[{"role":"user","content":"hi"}]}`)
	c, _ := newTestContext()

	req, err := svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "ollama-cloud-secret")
	require.NoError(t, err)
	require.NotNil(t, req)
	require.Equal(t, "https://ollama.com/v1/messages/count_tokens?beta=true", req.URL.String())
	require.Equal(t, "Bearer ollama-cloud-secret", getHeaderRaw(req.Header, "authorization"))
	require.Empty(t, apiKeyHeaderValue(req.Header), "Ollama Cloud count_tokens must not send x-api-key")
}

// TestAnthropicWireBuildersCountTokensPassthroughKeepsAPIKey is the negative
// half: a plain Anthropic key and a look-alike host must keep x-api-key.
func TestAnthropicWireBuildersCountTokensPassthroughKeepsAPIKey(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-haiku-4-5","messages":[{"role":"user","content":"hi"}]}`)

	cases := []struct {
		name    string
		account *Account
	}{
		{"plain anthropic key", newAnthropicAPIKeyAccountForTest()},
		{"look-alike host", &Account{
			ID:          9405,
			Platform:    PlatformOpenAI,
			Type:        AccountTypeAPIKey,
			Concurrency: 1,
			Credentials: map[string]any{
				"api_key":  "lookalike-secret",
				"base_url": "https://ollama.com.evil.example",
			},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestContext()
			req, err := svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, tc.account, body, "synthetic-key")
			require.NoError(t, err)
			require.NotNil(t, req)
			require.Empty(t, getHeaderRaw(req.Header, "authorization"), "must not switch to Bearer")
			require.Equal(t, "synthetic-key", apiKeyHeaderValue(req.Header))
		})
	}
}

// TestAnthropicWireBuildersCountTokensPassthroughOAuthUnaffected guards the type
// check: an OAuth account on the Ollama Cloud host must not take the Bearer branch.
func TestAnthropicWireBuildersCountTokensPassthroughOAuthUnaffected(t *testing.T) {
	account := &Account{
		ID:          9406,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeOAuth,
		Concurrency: 1,
		Credentials: map[string]any{
			"access_token": "synthetic-oauth-token",
			"base_url":     "https://ollama.com",
		},
	}
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"claude-haiku-4-5","messages":[{"role":"user","content":"hi"}]}`)
	c, _ := newTestContext()

	req, err := svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "synthetic-oauth-token")
	require.NoError(t, err)
	require.NotNil(t, req)
	require.Empty(t, getHeaderRaw(req.Header, "authorization"))
	require.Equal(t, "synthetic-oauth-token", apiKeyHeaderValue(req.Header))
}

// TestAnthropicBuilderURLsOllamaCloudV1Normalization pins the outbound URL of
// every Anthropic builder (Messages wire, Messages passthrough, count_tokens
// wire, count_tokens passthrough) as a pure in-memory table. An official Ollama
// Cloud base that already ends in /v1 must not produce /v1/v1. Every other base,
// including look-alike hosts and sub-paths, keeps its existing URL.
func TestAnthropicBuilderURLsOllamaCloudV1Normalization(t *testing.T) {
	cases := []struct {
		name         string
		base         string
		wantMessages string
		wantCountTok string
	}{
		{
			name:         "official bare host",
			base:         "https://ollama.com",
			wantMessages: "https://ollama.com/v1/messages?beta=true",
			wantCountTok: "https://ollama.com/v1/messages/count_tokens?beta=true",
		},
		{
			name:         "official bare host trailing slash",
			base:         "https://ollama.com/",
			wantMessages: "https://ollama.com/v1/messages?beta=true",
			wantCountTok: "https://ollama.com/v1/messages/count_tokens?beta=true",
		},
		{
			name:         "official host with /v1",
			base:         "https://ollama.com/v1",
			wantMessages: "https://ollama.com/v1/messages?beta=true",
			wantCountTok: "https://ollama.com/v1/messages/count_tokens?beta=true",
		},
		{
			name:         "official www host with /v1 and trailing slash",
			base:         "https://www.ollama.com/v1/",
			wantMessages: "https://www.ollama.com/v1/messages?beta=true",
			wantCountTok: "https://www.ollama.com/v1/messages/count_tokens?beta=true",
		},
		{
			name:         "official sub-path is not normalized",
			base:         "https://ollama.com/api",
			wantMessages: "https://ollama.com/api/v1/messages?beta=true",
			wantCountTok: "https://ollama.com/api/v1/messages/count_tokens?beta=true",
		},
		{
			name:         "look-alike host with /v1 is not normalized",
			base:         "https://ollama.com.evil.example/v1",
			wantMessages: "https://ollama.com.evil.example/v1/v1/messages?beta=true",
			wantCountTok: "https://ollama.com.evil.example/v1/v1/messages/count_tokens?beta=true",
		},
		{
			name:         "custom upstream with /v1 keeps existing behavior",
			base:         "https://anthropic.example.com/v1",
			wantMessages: "https://anthropic.example.com/v1/v1/messages?beta=true",
			wantCountTok: "https://anthropic.example.com/v1/v1/messages/count_tokens?beta=true",
		},
		{
			name:         "custom subpath keeps existing behavior",
			base:         "https://gateway.example.com/custom",
			wantMessages: "https://gateway.example.com/custom/v1/messages?beta=true",
			wantCountTok: "https://gateway.example.com/custom/v1/messages/count_tokens?beta=true",
		},
	}
	body := []byte(`{"model":"claude-haiku-4-5","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := newAnthropicAPIKeyAccountForTest()
			account.Credentials["base_url"] = tc.base
			svc := &GatewayService{cfg: &config.Config{}}

			t.Run("messages wire", func(t *testing.T) {
				c := t25GatewayContext(t)
				req, _, err := svc.buildUpstreamRequestWithWireBody(context.Background(), c, account, body, "synthetic-key", "apikey", "claude-haiku-4-5", false, false)
				require.NoError(t, err)
				require.NotNil(t, req)
				require.Equal(t, tc.wantMessages, req.URL.String())
			})
			t.Run("messages passthrough", func(t *testing.T) {
				c, _ := newTestContext()
				req, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "synthetic-key")
				require.NoError(t, err)
				require.NotNil(t, req)
				require.Equal(t, tc.wantMessages, req.URL.String())
			})
			t.Run("count_tokens wire", func(t *testing.T) {
				c := t25GatewayContext(t)
				req, err := svc.buildCountTokensRequest(context.Background(), c, account, body, "synthetic-key", "apikey", "claude-haiku-4-5", false)
				require.NoError(t, err)
				require.NotNil(t, req)
				require.Equal(t, tc.wantCountTok, req.URL.String())
			})
			t.Run("count_tokens passthrough", func(t *testing.T) {
				c, _ := newTestContext()
				req, err := svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "synthetic-key")
				require.NoError(t, err)
				require.NotNil(t, req)
				require.Equal(t, tc.wantCountTok, req.URL.String())
			})
		})
	}
}
