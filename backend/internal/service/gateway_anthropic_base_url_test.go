//go:build unit

package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// t25DeepSeekAccount builds a DeepSeek API-key account whose api_base_urls map
// is supplied by the test. base_url is the generic OpenAI-compatible endpoint.
func t25DeepSeekAccount(protocol string, apiBaseURLs map[string]any) *Account {
	return &Account{
		ID:       8075,
		Platform: PlatformDeepSeek,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":       "test-key",
			"base_url":      "https://api.deepseek.com",
			"api_protocol":  protocol,
			"api_base_urls": apiBaseURLs,
		},
	}
}

func t25GatewayContext(t *testing.T) *gin.Context {
	t.Helper()
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	return c
}

func TestAnthropicProtocolBaseURL_Selection(t *testing.T) {
	t.Run("adaptive with anthropic base returns it with trailing slash trimmed", func(t *testing.T) {
		account := t25DeepSeekAccount(OpenAIAPIProtocolAdaptive, map[string]any{
			OpenAIAPIProtocolAnthropic: "https://anthropic.example.com/",
		})
		require.Equal(t, "https://anthropic.example.com", account.GetAnthropicProtocolBaseURL())
	})

	t.Run("adaptive without anthropic base falls back to base_url", func(t *testing.T) {
		account := t25DeepSeekAccount(OpenAIAPIProtocolAdaptive, map[string]any{
			OpenAIAPIProtocolChat: "https://chat.example.com",
		})
		require.Equal(t, "https://api.deepseek.com", account.GetAnthropicProtocolBaseURL())
	})

	t.Run("fixed chat_completions ignores anthropic base", func(t *testing.T) {
		account := t25DeepSeekAccount(OpenAIAPIProtocolChat, map[string]any{
			OpenAIAPIProtocolAnthropic: "https://anthropic.example.com",
			OpenAIAPIProtocolChat:      "https://chat.example.com",
		})
		require.Equal(t, "https://api.deepseek.com", account.GetAnthropicProtocolBaseURL())
	})

	t.Run("ordinary anthropic api key keeps base_url", func(t *testing.T) {
		account := &Account{
			Platform: PlatformAnthropic,
			Type:     AccountTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "test-key",
				"base_url": "https://custom-anthropic.example.com",
			},
		}
		require.Equal(t, "https://custom-anthropic.example.com", account.GetAnthropicProtocolBaseURL())
	})

	t.Run("nil account returns empty", func(t *testing.T) {
		var account *Account
		require.Equal(t, "", account.GetAnthropicProtocolBaseURL())
	})
}

func TestAnthropicGatewayBaseURL_AdaptiveRoutesMessagesAndCountTokens(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"deepseek-chat","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	account := t25DeepSeekAccount(OpenAIAPIProtocolAdaptive, map[string]any{
		OpenAIAPIProtocolAnthropic: "https://anthropic.example.com",
		OpenAIAPIProtocolChat:      "https://chat.example.com",
	})
	c := t25GatewayContext(t)

	req, err := svc.buildUpstreamRequest(context.Background(), c, account, body, "test-key", "apikey", "deepseek-chat", false, false)
	require.NoError(t, err)
	require.Equal(t, "https://anthropic.example.com/v1/messages?beta=true", req.URL.String())

	countReq, err := svc.buildCountTokensRequest(context.Background(), c, account, body, "test-key", "apikey", "deepseek-chat", false)
	require.NoError(t, err)
	require.Equal(t, "https://anthropic.example.com/v1/messages/count_tokens?beta=true", countReq.URL.String())
}

func TestAnthropicGatewayBaseURL_AdaptiveWithoutAnthropicBaseKeepsFallback(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"deepseek-chat","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	account := t25DeepSeekAccount(OpenAIAPIProtocolAdaptive, map[string]any{
		OpenAIAPIProtocolChat: "https://chat.example.com",
	})
	c := t25GatewayContext(t)

	req, err := svc.buildUpstreamRequest(context.Background(), c, account, body, "test-key", "apikey", "deepseek-chat", false, false)
	require.NoError(t, err)
	require.Equal(t, "https://api.deepseek.com/v1/messages?beta=true", req.URL.String())
}

func TestAnthropicGatewayBaseURL_PassthroughUsesSelectedBase(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"deepseek-v4-flash","max_tokens":256000,"messages":[{"role":"user","content":"hi"}]}`)

	account := t25DeepSeekAccount(OpenAIAPIProtocolAdaptive, map[string]any{
		OpenAIAPIProtocolAnthropic: "https://anthropic.example.com",
	})
	c := t25GatewayContext(t)

	passthroughReq, err := svc.buildUpstreamRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "test-key")
	require.NoError(t, err)
	require.Equal(t, "https://anthropic.example.com/v1/messages?beta=true", passthroughReq.URL.String())
	// The messages passthrough writes the wire-cased key directly (setHeaderRaw),
	// so the raw map entry is checked. Header.Get would canonicalize and miss it.
	require.Equal(t, []string{"test-key"}, passthroughReq.Header["x-api-key"]) //nolint:staticcheck // SA1008: setHeaderRaw writes the wire-cased key; the raw map entry is the assertion, and Header.Get would canonicalize and miss it.

	countPassthroughReq, err := svc.buildCountTokensRequestAnthropicAPIKeyPassthrough(context.Background(), c, account, body, "test-key")
	require.NoError(t, err)
	require.Equal(t, "https://anthropic.example.com/v1/messages/count_tokens?beta=true", countPassthroughReq.URL.String())
	require.Equal(t, "test-key", countPassthroughReq.Header.Get("x-api-key"))
}

func TestAnthropicGatewayBaseURL_ChatProtocolDoesNotRouteToAnthropicBase(t *testing.T) {
	svc := &GatewayService{cfg: &config.Config{}}
	body := []byte(`{"model":"deepseek-chat","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`)

	account := t25DeepSeekAccount(OpenAIAPIProtocolChat, map[string]any{
		OpenAIAPIProtocolAnthropic: "https://anthropic.example.com",
	})
	req, err := svc.buildUpstreamRequest(context.Background(), t25GatewayContext(t), account, body, "test-key", "apikey", "deepseek-chat", false, false)
	require.NoError(t, err)
	require.Equal(t, "https://api.deepseek.com/v1/messages?beta=true", req.URL.String())
}
