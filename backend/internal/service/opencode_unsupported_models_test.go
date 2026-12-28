//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestForwardOpenCodeUnsupportedModels_ChatCompletionsReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := &Account{
		ID:       101,
		Platform: PlatformOpenCodeGo,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "test-key",
			"account_mode": AccountModeZen,
		},
	}

	upstream := &httpUpstreamRecorder{err: errors.New("unexpected upstream request")}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{},
		httpUpstream: upstream,
	}

	for _, model := range []string{"gemini-3.8-flash", "jev-1.13", "opencode/gemini-3.7-flash", "opencode-go/jev-1.13-free"} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		body := []byte(`{"model":"` + model + `","messages":[{"role":"user","content":"hello"}]}`)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

		result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
		require.Nil(t, result)
		require.Error(t, err)
		require.Contains(t, err.Error(), "opencode unsupported model")

		require.Equal(t, http.StatusBadRequest, rec.Code)
		respBody := rec.Body.String()
		require.Equal(t, "invalid_request_error", gjson.Get(respBody, "error.type").String())
		require.Equal(t, "model_not_supported", gjson.Get(respBody, "error.code").String())
		require.Contains(t, gjson.Get(respBody, "error.message").String(), "not supported on OpenCode standard gateway")
		require.Empty(t, upstream.requests)
	}
}

func TestForwardOpenCodeUnsupportedModels_ResponsesReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := &Account{
		ID:       102,
		Platform: PlatformOpenCodeGo,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "test-key",
			"account_mode": AccountModeZen,
		},
	}

	upstream := &httpUpstreamRecorder{err: errors.New("unexpected upstream request")}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{},
		httpUpstream: upstream,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-3.8-flash","input":[{"role":"user","content":"hello"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))

	result, err := svc.Forward(context.Background(), c, account, body)
	require.Nil(t, result)
	require.Error(t, err)
	require.Contains(t, err.Error(), "opencode unsupported model")

	require.Equal(t, http.StatusBadRequest, rec.Code)
	respBody := rec.Body.String()
	require.Equal(t, "invalid_request_error", gjson.Get(respBody, "error.type").String())
	require.Equal(t, "model_not_supported", gjson.Get(respBody, "error.code").String())
	require.Empty(t, upstream.requests)
}

func TestForwardOpenCodeUnsupportedModels_MessagesReturns400(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := &Account{
		ID:       103,
		Platform: PlatformOpenCodeGo,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "test-key",
			"account_mode": AccountModeZen,
		},
	}

	upstream := &httpUpstreamRecorder{err: errors.New("unexpected upstream request")}
	svc := &OpenAIGatewayService{
		cfg:          &config.Config{},
		httpUpstream: upstream,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-3.8-flash","messages":[{"role":"user","content":"hello"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))

	result, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
	require.Nil(t, result)
	require.Error(t, err)
	require.Contains(t, err.Error(), "opencode unsupported model")

	require.Equal(t, http.StatusBadRequest, rec.Code)
	respBody := rec.Body.String()
	require.Equal(t, "invalid_request_error", gjson.Get(respBody, "error.type").String())
	require.Contains(t, gjson.Get(respBody, "error.message").String(), "not supported on OpenCode standard gateway")
	require.Empty(t, upstream.requests)
}

func TestOpenCodeUnsupportedModelsRejectMappedAliasesBeforeProtocolSelection(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ingresses := []struct {
		name    string
		path    string
		body    []byte
		forward func(*OpenAIGatewayService, *gin.Context, *Account, []byte) error
	}{
		{
			name: "responses",
			path: "/v1/responses",
			body: []byte(`{"model":"public-model","input":"hi"}`),
			forward: func(svc *OpenAIGatewayService, c *gin.Context, account *Account, body []byte) error {
				_, err := svc.Forward(context.Background(), c, account, body)
				return err
			},
		},
		{
			name: "chat_completions",
			path: "/v1/chat/completions",
			body: []byte(`{"model":"public-model","messages":[{"role":"user","content":"hi"}]}`),
			forward: func(svc *OpenAIGatewayService, c *gin.Context, account *Account, body []byte) error {
				_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
				return err
			},
		},
		{
			name: "messages",
			path: "/v1/messages",
			body: []byte(`{"model":"public-model","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`),
			forward: func(svc *OpenAIGatewayService, c *gin.Context, account *Account, body []byte) error {
				_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
				return err
			},
		},
	}

	for _, ingress := range ingresses {
		for _, protocol := range []string{APIProtocolAdaptive, APIProtocolResponses, APIProtocolChatCompletions, APIProtocolAnthropic} {
			for _, mode := range []string{AccountModeGo, AccountModeZen} {
				t.Run(ingress.name+"/"+protocol+"/"+mode, func(t *testing.T) {
					account := &Account{
						ID:       105,
						Platform: PlatformOpenCodeGo,
						Type:     AccountTypeAPIKey,
						Credentials: map[string]any{
							"api_key":        "test-key",
							"api_protocol":   protocol,
							"account_mode":   mode,
							"model_mapping":  map[string]any{"public-model": "gemini-3.8-flash"},
							"protocol_rules": []any{map[string]any{"pattern": "*", "protocol": APIProtocolChatCompletions}},
						},
					}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, ingress.path, bytes.NewReader(ingress.body))
					upstream := &httpUpstreamRecorder{err: errors.New("unexpected upstream request")}
					svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}

					err := ingress.forward(svc, c, account, ingress.body)
					require.ErrorContains(t, err, "opencode unsupported model: gemini-3.8-flash")
					require.Equal(t, http.StatusBadRequest, rec.Code)
					require.Empty(t, upstream.requests)
				})
			}
		}
	}
}

func TestAccountTestService_OpenCodeUnsupportedModelReturnsError(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/test", nil)

	account := &Account{
		ID:       104,
		Platform: PlatformOpenCodeGo,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_protocol":  APIProtocolChatCompletions,
			"model_mapping": map[string]any{"public-model": "jev-1.13"},
		},
	}

	svc := &AccountTestService{}
	err := svc.testOpenCodeGoAccountConnection(c, account, "gemini-3.8-flash", "hi")
	require.ErrorContains(t, err, "not supported on OpenCode standard gateway")

	err = svc.testOpenCodeGoAccountConnection(c, account, "jev-1.13", "hi")
	require.ErrorContains(t, err, "not supported on OpenCode standard gateway")

	err = svc.testOpenCodeGoAccountConnection(c, account, "public-model", "hi")
	require.ErrorContains(t, err, "not supported on OpenCode standard gateway")
	require.ErrorContains(t, err, "jev-1.13")
}
