package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type geminiCompatHTTPUpstreamStub struct {
	response  *http.Response
	responses []*http.Response
	err       error
	calls     int
	lastReq   *http.Request
	lastBody  []byte
}

func (s *geminiCompatHTTPUpstreamStub) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	s.calls++
	s.lastReq = req
	if req != nil && req.Body != nil {
		s.lastBody, _ = io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(s.lastBody))
	}
	if s.err != nil {
		return nil, s.err
	}
	var base *http.Response
	if len(s.responses) > 0 {
		base = s.responses[0]
		s.responses = s.responses[1:]
	} else {
		base = s.response
	}
	if base == nil {
		return nil, fmt.Errorf("missing stub response")
	}
	resp := *base
	return &resp, nil
}

func (s *geminiCompatHTTPUpstreamStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestWriteGeminiNativeUpstreamError_RedactsLogsErrorsAndOpsContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logSink, restoreLogs := captureStructuredLog(t)
	defer restoreLogs()

	credential := syntheticGeminiCredential()
	upstreamMessage := fmt.Sprintf("provider rejected credential [%s] for model gemini-test", credential)
	body := []byte(fmt.Sprintf(`{"error":{"code":400,"message":%q,"status":"INVALID_ARGUMENT"}}`, upstreamMessage))
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
	svc.cfg.Gateway.LogUpstreamErrorBody = true
	svc.cfg.Gateway.LogUpstreamErrorBodyMaxBytes = 4096
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	err := svc.writeGeminiNativeUpstreamError(c, &Account{ID: 25, Platform: PlatformGemini}, &http.Response{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}, body, "req-w6", false)
	require.Error(t, err)
	require.NotContains(t, err.Error(), credential)
	require.Contains(t, err.Error(), "gemini upstream error: 400")
	require.Contains(t, err.Error(), "provider rejected credential [AQ.***]")
	require.False(t, logSink.ContainsMessage(credential))
	require.True(t, logSink.ContainsMessage("native upstream error 400"))
	require.True(t, logSink.ContainsMessage("INVALID_ARGUMENT"))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Equal(t, body, rec.Body.Bytes(), "client passthrough must remain unchanged")

	status, ok := c.Get(OpsUpstreamStatusCodeKey)
	require.True(t, ok)
	require.Equal(t, http.StatusBadRequest, status)
	opsMessage, ok := c.Get(OpsUpstreamErrorMessageKey)
	require.True(t, ok)
	require.NotContains(t, opsMessage, credential)
	opsDetail, ok := c.Get(OpsUpstreamErrorDetailKey)
	require.True(t, ok)
	sanitizedDetail, _ := sanitizeErrorBodyForStorage(fmt.Sprint(opsDetail), opsMaxStoredErrorBodyBytes)
	require.NotContains(t, sanitizedDetail, credential)
	eventsValue, ok := c.Get(OpsUpstreamErrorsKey)
	require.True(t, ok)
	events, ok := eventsValue.([]*OpsUpstreamErrorEvent)
	require.True(t, ok)
	require.Len(t, events, 1)
	require.NotContains(t, events[0].Message, credential)
	require.NotContains(t, redactGeminiCredentialText(events[0].Detail), credential)
}

func TestWriteGeminiNativeUpstreamError_RedactsErrorsWhenBodyLoggingDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	credential := syntheticGeminiCredential()
	body := []byte(fmt.Sprintf(`{"error":{"code":400,"message":"provider rejected %s","status":"INVALID_ARGUMENT"}}`, credential))
	svc := &GeminiMessagesCompatService{cfg: &config.Config{}}
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	err := svc.writeGeminiNativeUpstreamError(c, &Account{}, &http.Response{StatusCode: http.StatusBadRequest, Header: http.Header{}}, body, "", false)
	require.Error(t, err)
	require.NotContains(t, err.Error(), credential)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestGeminiForwardAsChatCompletions_OAuthRoutesToGeminiAndReturnsChatFormat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamBody := `data: {"response":{"candidates":[{"content":{"parts":[{"text":"hello from gemini"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3}}}` + "\n\n" +
		"data: [DONE]\n\n"
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		},
	}
	svc := &GeminiMessagesCompatService{
		tokenProvider: &GeminiTokenProvider{},
		httpUpstream:  httpStub,
		cfg:           &config.Config{},
	}
	account := &Account{
		ID:       101,
		Platform: PlatformGemini,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"access_token": "ya29.test-token",
			"project_id":   "project-1",
		},
		Concurrency: 1,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-2.5-flash","messages":[{"role":"user","content":"hi"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "gemini-2.5-flash", result.Model)
	require.Equal(t, 7, result.Usage.InputTokens)
	require.Equal(t, 3, result.Usage.OutputTokens)

	require.NotNil(t, httpStub.lastReq)
	require.Contains(t, httpStub.lastReq.URL.String(), "/v1internal:streamGenerateContent?alt=sse")
	require.Equal(t, "Bearer ya29.test-token", httpStub.lastReq.Header.Get("Authorization"))
	require.Empty(t, httpStub.lastReq.Header.Get("x-api-key"))
	require.Empty(t, httpStub.lastReq.Header.Get("anthropic-version"))

	var sent map[string]any
	sentBody, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(sentBody, &sent))
	require.Equal(t, "gemini-2.5-flash", sent["model"])
	require.Equal(t, "project-1", sent["project"])
	require.Contains(t, fmt.Sprint(sent["request"]), "hi")

	var got map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	require.Equal(t, "chat.completion", got["object"])
	require.Equal(t, "gemini-2.5-flash", got["model"])
	choices, ok := got["choices"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, choices)
	choice, ok := choices[0].(map[string]any)
	require.True(t, ok)
	message, ok := choice["message"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "assistant", message["role"])
	require.Equal(t, "hello from gemini", message["content"])
	usage, ok := got["usage"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(7), usage["prompt_tokens"])
	require.Equal(t, float64(3), usage["completion_tokens"])
	require.Equal(t, float64(10), usage["total_tokens"])
}

func TestGeminiForwardAsChatCompletions_StreamsOpenAIChunksFromGeminiSSE(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamBody := `data: {"candidates":[{"content":{"parts":[{"text":"hel"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":2}}` + "\n\n" +
		"data: [DONE]\n\n"
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		},
	}
	svc := &GeminiMessagesCompatService{
		httpUpstream: httpStub,
		cfg:          &config.Config{},
	}
	account := &Account{
		ID:       102,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "gemini-api-key",
		},
		Concurrency: 1,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-2.5-flash","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"hi"}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.True(t, result.Stream)
	require.Equal(t, 2, result.Usage.InputTokens)
	require.Equal(t, 2, result.Usage.OutputTokens)

	require.NotNil(t, httpStub.lastReq)
	require.Contains(t, httpStub.lastReq.URL.String(), "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse")
	require.Equal(t, "gemini-api-key", httpStub.lastReq.Header.Get("x-goog-api-key"))

	out := rec.Body.String()
	require.Contains(t, out, `"object":"chat.completion.chunk"`)
	require.Contains(t, out, `"role":"assistant"`)
	require.Contains(t, out, `"content":"hel"`)
	require.Contains(t, out, `"content":"lo"`)
	require.Contains(t, out, `"usage":{"prompt_tokens":2,"completion_tokens":2,"total_tokens":4}`)
	require.Contains(t, out, "data: [DONE]")
}

func TestGeminiForwardAsChatCompletions_ToolArgumentDeltaOmitsEmptyName(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamBody := `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"grep","args":{"pattern":"context_window"}}}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2}}` + "\n\n" +
		"data: [DONE]\n\n"
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(upstreamBody)),
		},
	}
	svc := &GeminiMessagesCompatService{httpUpstream: httpStub, cfg: &config.Config{}}
	account := &Account{
		ID:       103,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "gemini-api-key",
		},
		Concurrency: 1,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{"model":"gemini-2.5-flash","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"search"}],"tools":[{"type":"function","function":{"name":"grep","parameters":{"type":"object"}}}]}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	assertGeminiToolCallWireNameAndArguments(t, rec.Body.String(), "grep", `{"pattern":"context_window"}`)
}

func assertGeminiToolCallWireNameAndArguments(t *testing.T, body, expectedName, expectedArguments string) {
	t.Helper()

	name := ""
	arguments := ""
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var payload map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload))
		choices, _ := payload["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		toolCalls, _ := delta["tool_calls"].([]any)
		for _, rawToolCall := range toolCalls {
			toolCall, _ := rawToolCall.(map[string]any)
			function, _ := toolCall["function"].(map[string]any)
			if wireName, exists := function["name"]; exists {
				require.NotEmpty(t, wireName)
				wireNameString, ok := wireName.(string)
				require.True(t, ok)
				name = wireNameString
			}
			if wireArguments, exists := function["arguments"]; exists {
				wireArgumentsString, ok := wireArguments.(string)
				require.True(t, ok)
				arguments += wireArgumentsString
			}
		}
	}

	require.NotContains(t, body, `"name":""`)
	require.Equal(t, expectedName, name)
	require.Equal(t, expectedArguments, arguments)
	require.Contains(t, body, `"finish_reason":"tool_calls"`)
	require.Contains(t, body, "data: [DONE]")
}

// TestConvertClaudeToolsToGeminiTools_CustomType 测试custom类型工具转换
func TestConvertClaudeToolsToGeminiTools_CustomType(t *testing.T) {
	tests := []struct {
		name        string
		tools       any
		expectedLen int
		description string
	}{
		{
			name: "Standard tools",
			tools: []any{
				map[string]any{
					"name":         "get_weather",
					"description":  "Get weather info",
					"input_schema": map[string]any{"type": "object"},
				},
			},
			expectedLen: 1,
			description: "标准工具格式应该正常转换",
		},
		{
			name: "Custom type tool (MCP format)",
			tools: []any{
				map[string]any{
					"type": "custom",
					"name": "mcp_tool",
					"custom": map[string]any{
						"description":  "MCP tool description",
						"input_schema": map[string]any{"type": "object"},
					},
				},
			},
			expectedLen: 1,
			description: "Custom类型工具应该从custom字段读取",
		},
		{
			name: "Mixed standard and custom tools",
			tools: []any{
				map[string]any{
					"name":         "standard_tool",
					"description":  "Standard",
					"input_schema": map[string]any{"type": "object"},
				},
				map[string]any{
					"type": "custom",
					"name": "custom_tool",
					"custom": map[string]any{
						"description":  "Custom",
						"input_schema": map[string]any{"type": "object"},
					},
				},
			},
			expectedLen: 1,
			description: "混合工具应该都能正确转换",
		},
		{
			name: "Custom tool without custom field",
			tools: []any{
				map[string]any{
					"type": "custom",
					"name": "invalid_custom",
					// 缺少 custom 字段
				},
			},
			expectedLen: 0, // 应该被跳过
			description: "缺少custom字段的custom工具应该被跳过",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := convertClaudeToolsToGeminiTools(tt.tools)

			if tt.expectedLen == 0 {
				if result != nil {
					t.Errorf("%s: expected nil result, got %v", tt.description, result)
				}
				return
			}

			if result == nil {
				t.Fatalf("%s: expected non-nil result", tt.description)
			}

			if len(result) != 1 {
				t.Errorf("%s: expected 1 tool declaration, got %d", tt.description, len(result))
				return
			}

			toolDecl, ok := result[0].(map[string]any)
			if !ok {
				t.Fatalf("%s: result[0] is not map[string]any", tt.description)
			}

			funcDecls, ok := toolDecl["functionDeclarations"].([]any)
			if !ok {
				t.Fatalf("%s: functionDeclarations is not []any", tt.description)
			}

			toolsArr, _ := tt.tools.([]any)
			expectedFuncCount := 0
			for _, tool := range toolsArr {
				toolMap, _ := tool.(map[string]any)
				if toolMap["name"] != "" {
					// 检查是否为有效的custom工具
					if toolMap["type"] == "custom" {
						if toolMap["custom"] != nil {
							expectedFuncCount++
						}
					} else {
						expectedFuncCount++
					}
				}
			}

			if len(funcDecls) != expectedFuncCount {
				t.Errorf("%s: expected %d function declarations, got %d",
					tt.description, expectedFuncCount, len(funcDecls))
			}
		})
	}
}

func TestConvertClaudeToolsToGeminiTools_PreservesWebSearchAlongsideFunctions(t *testing.T) {
	tools := []any{
		map[string]any{
			"name":         "get_weather",
			"description":  "Get weather info",
			"input_schema": map[string]any{"type": "object"},
		},
		map[string]any{
			"type": "web_search_20250305",
			"name": "web_search",
		},
	}

	result := convertClaudeToolsToGeminiTools(tools)
	require.Len(t, result, 2)

	functionDecl, ok := result[0].(map[string]any)
	require.True(t, ok)
	funcDecls, ok := functionDecl["functionDeclarations"].([]any)
	require.True(t, ok)
	require.Len(t, funcDecls, 1)

	searchDecl, ok := result[1].(map[string]any)
	require.True(t, ok)
	googleSearch, ok := searchDecl["googleSearch"].(map[string]any)
	require.True(t, ok)
	require.Empty(t, googleSearch)
}

func TestGeminiHandleNativeNonStreamingResponse_DebugDisabledDoesNotEmitHeaderLogs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	logSink, restore := captureStructuredLog(t)
	defer restore()

	svc := &GeminiMessagesCompatService{
		cfg: &config.Config{
			Gateway: config.GatewayConfig{
				GeminiDebugResponseHeaders: false,
			},
		},
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Type":      []string{"application/json"},
			"X-RateLimit-Limit": []string{"60"},
		},
		Body: io.NopCloser(strings.NewReader(`{"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":2}}`)),
	}

	usage, err := svc.handleNativeNonStreamingResponse(c, resp, false)
	require.NoError(t, err)
	require.NotNil(t, usage)
	require.False(t, logSink.ContainsMessage("[GeminiAPI]"), "debug 关闭时不应输出 Gemini 响应头日志")
}

func TestGeminiForwardNative_GenerateContentLocalResponseCacheHit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{
		localResponseCache: true,
		expiresAt:          time.Now().Add(time.Minute).UnixNano(),
	})
	defer gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})

	upstreamJSON := `{"candidates":[{"content":{"parts":[{"text":"cached gemini"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":7,"cachedContentTokenCount":2}}`
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}, "x-request-id": []string{"gemini-cache-1"}},
			Body:       io.NopCloser(strings.NewReader(upstreamJSON)),
		},
	}
	store := &localResponseCacheGatewayTestStore{}
	repo := newRuntimeSettingRepoStub()
	repo.values[SettingKeyLocalResponseCacheEnabled] = "true"
	svc := &GeminiMessagesCompatService{
		httpUpstream:         httpStub,
		cfg:                  &config.Config{},
		cache:                store,
		settingService:       &SettingService{settingRepo: repo},
		responseHeaderFilter: compileResponseHeaderFilter(&config.Config{}),
	}
	groupID := int64(3)
	account := &Account{ID: 201, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "gemini-api-key"}, Concurrency: 1}
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"temperature":0.1}}`)

	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
	c1.Set("api_key", &APIKey{ID: 10, GroupID: &groupID})
	result1, err := svc.ForwardNative(context.Background(), c1, account, "gemini-2.5-flash", "generateContent", false, body)
	require.NoError(t, err)
	require.NotNil(t, result1)
	require.Equal(t, 1, httpStub.calls)
	require.JSONEq(t, upstreamJSON, rec1.Body.String())
	require.NotEmpty(t, store.entries)
	require.Equal(t, 10, result1.Usage.InputTokens)
	require.Equal(t, 7, result1.Usage.OutputTokens)
	require.Equal(t, 2, result1.Usage.CacheReadInputTokens)

	httpStub.response = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"should not call"}]}}]}`)),
	}
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
	c2.Set("api_key", &APIKey{ID: 10, GroupID: &groupID})
	result2, err := svc.ForwardNative(context.Background(), c2, account, "gemini-2.5-flash", "generateContent", false, body)
	require.NoError(t, err)
	require.NotNil(t, result2)
	require.Equal(t, 1, httpStub.calls, "second identical generateContent request must be served from local response cache")
	require.Equal(t, LocalResponseCacheHeaderHit, rec2.Header().Get(LocalResponseCacheHeader))
	require.JSONEq(t, upstreamJSON, rec2.Body.String())
	require.Equal(t, 10, result2.Usage.InputTokens)
	require.Equal(t, 7, result2.Usage.OutputTokens)
	require.Equal(t, 2, result2.Usage.CacheReadInputTokens)
}

func TestGeminiForwardNative_StreamGenerateContentLocalResponseCacheHit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{
		localResponseCache: true,
		expiresAt:          time.Now().Add(time.Minute).UnixNano(),
	})
	defer gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})

	upstreamSSE := `data: {"candidates":[{"content":{"parts":[{"text":"cached gemini stream"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":5,"cachedContentTokenCount":3}}` + "\n\n" +
		"data: [DONE]\n\n"
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}, "x-request-id": []string{"gemini-stream-cache-1"}},
			Body:       io.NopCloser(strings.NewReader(upstreamSSE)),
		},
	}
	store := &localResponseCacheGatewayTestStore{}
	repo := newRuntimeSettingRepoStub()
	repo.values[SettingKeyLocalResponseCacheEnabled] = "true"
	svc := &GeminiMessagesCompatService{
		httpUpstream:         httpStub,
		cfg:                  &config.Config{},
		cache:                store,
		settingService:       &SettingService{settingRepo: repo},
		responseHeaderFilter: compileResponseHeaderFilter(&config.Config{}),
	}
	groupID := int64(3)
	account := &Account{ID: 204, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "gemini-api-key"}, Concurrency: 1}
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello stream"}]}],"generationConfig":{"temperature":0.1}}`)

	rec1 := httptest.NewRecorder()
	c1, _ := gin.CreateTestContext(rec1)
	c1.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", bytes.NewReader(body))
	c1.Set("api_key", &APIKey{ID: 10, GroupID: &groupID})
	result1, err := svc.ForwardNative(context.Background(), c1, account, "gemini-2.5-flash", "streamGenerateContent", true, body)
	require.NoError(t, err)
	require.NotNil(t, result1)
	require.True(t, result1.Stream)
	require.Equal(t, 1, httpStub.calls)
	require.Equal(t, upstreamSSE, rec1.Body.String())
	require.Len(t, store.entries, 1)
	require.Equal(t, 8, result1.Usage.InputTokens)
	require.Equal(t, 5, result1.Usage.OutputTokens)
	require.Equal(t, 3, result1.Usage.CacheReadInputTokens)

	httpStub.response = &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
		Body:       io.NopCloser(strings.NewReader(`data: {"candidates":[{"content":{"parts":[{"text":"should not call"}]}}]}` + "\n\n")),
	}
	rec2 := httptest.NewRecorder()
	c2, _ := gin.CreateTestContext(rec2)
	c2.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", bytes.NewReader(body))
	c2.Set("api_key", &APIKey{ID: 10, GroupID: &groupID})
	result2, err := svc.ForwardNative(context.Background(), c2, account, "gemini-2.5-flash", "streamGenerateContent", true, body)
	require.NoError(t, err)
	require.NotNil(t, result2)
	require.Equal(t, 1, httpStub.calls, "second identical streamGenerateContent request must be served from local response cache")
	require.Equal(t, LocalResponseCacheHeaderHit, rec2.Header().Get(LocalResponseCacheHeader))
	require.Contains(t, rec2.Header().Get("Content-Type"), "text/event-stream")
	require.Equal(t, upstreamSSE, rec2.Body.String())
	require.Equal(t, 8, result2.Usage.InputTokens)
	require.Equal(t, 5, result2.Usage.OutputTokens)
	require.Equal(t, 3, result2.Usage.CacheReadInputTokens)
}

func TestGeminiForwardNative_StreamGenerateContentLocalResponseCacheSkipsIncompleteStream(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{
		localResponseCache: true,
		expiresAt:          time.Now().Add(time.Minute).UnixNano(),
	})
	defer gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})

	incompleteSSE := `data: {"candidates":[{"content":{"parts":[{"text":"partial gemini stream"}]}}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}` + "\n\n"
	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(incompleteSSE)),
		},
	}
	store := &localResponseCacheGatewayTestStore{}
	repo := newRuntimeSettingRepoStub()
	repo.values[SettingKeyLocalResponseCacheEnabled] = "true"
	svc := &GeminiMessagesCompatService{
		httpUpstream:         httpStub,
		cfg:                  &config.Config{},
		cache:                store,
		settingService:       &SettingService{settingRepo: repo},
		responseHeaderFilter: compileResponseHeaderFilter(&config.Config{}),
	}
	groupID := int64(3)
	account := &Account{ID: 205, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "gemini-api-key"}, Concurrency: 1}
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello incomplete stream"}]}],"generationConfig":{"temperature":0.1}}`)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse", bytes.NewReader(body))
	c.Set("api_key", &APIKey{ID: 10, GroupID: &groupID})
	result, err := svc.ForwardNative(context.Background(), c, account, "gemini-2.5-flash", "streamGenerateContent", true, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, incompleteSSE, rec.Body.String())
	require.Empty(t, store.entries, "Gemini streams without a supported completion marker must not be cached")
	require.Equal(t, 4, result.Usage.InputTokens)
	require.Equal(t, 2, result.Usage.OutputTokens)
}

func TestGeminiForwardNative_GenerateContentLocalResponseCacheBypassesTools(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{
		localResponseCache: true,
		expiresAt:          time.Now().Add(time.Minute).UnixNano(),
	})
	defer gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})

	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"tool response"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}`)),
		},
	}
	store := &localResponseCacheGatewayTestStore{}
	repo := newRuntimeSettingRepoStub()
	repo.values[SettingKeyLocalResponseCacheEnabled] = "true"
	svc := &GeminiMessagesCompatService{
		httpUpstream:         httpStub,
		cfg:                  &config.Config{},
		cache:                store,
		settingService:       &SettingService{settingRepo: repo},
		responseHeaderFilter: compileResponseHeaderFilter(&config.Config{}),
	}
	groupID := int64(3)
	account := &Account{ID: 202, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "gemini-api-key"}, Concurrency: 1}
	body := []byte(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather"}]}]}`)

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
	c.Set("api_key", &APIKey{ID: 10, GroupID: &groupID})
	result, err := svc.ForwardNative(context.Background(), c, account, "gemini-2.5-flash", "generateContent", false, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, 1, httpStub.calls)
	require.Empty(t, store.entries, "Gemini tool requests must bypass local response cache")
}

func TestGeminiForwardNative_GenerateContentLocalResponseCacheBypassesGeminiUnsafeFields(t *testing.T) {
	gin.SetMode(gin.TestMode)
	gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{
		localResponseCache: true,
		expiresAt:          time.Now().Add(time.Minute).UnixNano(),
	})
	defer gatewayForwardingCache.Store(&cachedGatewayForwardingSettings{})

	tests := []struct {
		name string
		body string
	}{
		{
			name: "generationConfig high temperature",
			body: `{"contents":[{"role":"user","parts":[{"text":"hello"}]}],"generationConfig":{"temperature":0.9}}`,
		},
		{
			name: "inlineData image",
			body: `{"contents":[{"role":"user","parts":[{"inlineData":{"mimeType":"image/png","data":"AAAA"}}]}],"generationConfig":{"temperature":0.1}}`,
		},
		{
			name: "fileData image",
			body: `{"contents":[{"role":"user","parts":[{"fileData":{"mimeType":"image/png","fileUri":"gs://bucket/a.png"}}]}],"generationConfig":{"temperature":0.1}}`,
		},
		{
			name: "functionCall part",
			body: `{"contents":[{"role":"model","parts":[{"functionCall":{"name":"get_weather","args":{"city":"SZ"}}}]}],"generationConfig":{"temperature":0.1}}`,
		},
		{
			name: "functionResponse part",
			body: `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"get_weather","response":{"temp":30}}}]}],"generationConfig":{"temperature":0.1}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			httpStub := &geminiCompatHTTPUpstreamStub{
				response: &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"unsafe response"}]}}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}`)),
				},
			}
			store := &localResponseCacheGatewayTestStore{}
			repo := newRuntimeSettingRepoStub()
			repo.values[SettingKeyLocalResponseCacheEnabled] = "true"
			svc := &GeminiMessagesCompatService{
				httpUpstream:         httpStub,
				cfg:                  &config.Config{},
				cache:                store,
				settingService:       &SettingService{settingRepo: repo},
				responseHeaderFilter: compileResponseHeaderFilter(&config.Config{}),
			}
			groupID := int64(3)
			account := &Account{ID: 203, Platform: PlatformGemini, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "gemini-api-key"}, Concurrency: 1}
			body := []byte(tt.body)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent", bytes.NewReader(body))
			c.Set("api_key", &APIKey{ID: 10, GroupID: &groupID})
			result, err := svc.ForwardNative(context.Background(), c, account, "gemini-2.5-flash", "generateContent", false, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, 1, httpStub.calls)
			require.Empty(t, store.entries, "unsafe Gemini request must bypass local response cache")
		})
	}
}

func TestGeminiMessagesCompatServiceForward_PreservesRequestedModelAndMappedUpstreamModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"x-request-id": []string{"gemini-req-1"}},
			Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`)),
		},
	}
	svc := &GeminiMessagesCompatService{httpUpstream: httpStub, cfg: &config.Config{}}
	account := &Account{
		ID:   1,
		Type: AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "test-key",
			"model_mapping": map[string]any{
				"claude-sonnet-4": "claude-sonnet-4-20250514",
			},
		},
	}
	body := []byte(`{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "claude-sonnet-4", result.Model)
	require.Equal(t, "claude-sonnet-4-20250514", result.UpstreamModel)
	require.Equal(t, 1, httpStub.calls)
	require.NotNil(t, httpStub.lastReq)
	require.Contains(t, httpStub.lastReq.URL.String(), "/models/claude-sonnet-4-20250514:")
}

func TestGeminiMessagesCompatServiceForward_NormalizesWebSearchToolForAIStudio(t *testing.T) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"x-request-id": []string{"gemini-req-2"}},
			Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"parts":[{"text":"hello"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`)),
		},
	}
	svc := &GeminiMessagesCompatService{httpUpstream: httpStub, cfg: &config.Config{}}
	account := &Account{
		ID:   1,
		Type: AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "test-key",
		},
	}
	body := []byte(`{"model":"claude-sonnet-4","max_tokens":16,"messages":[{"role":"user","content":"hello"}],"tools":[{"name":"get_weather","description":"Get weather info","input_schema":{"type":"object"}},{"type":"web_search_20250305","name":"web_search"}]}`)

	result, err := svc.Forward(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.NotNil(t, httpStub.lastReq)

	postedBody, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)

	var posted map[string]any
	require.NoError(t, json.Unmarshal(postedBody, &posted))
	tools, ok := posted["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 2)

	searchTool, ok := tools[1].(map[string]any)
	require.True(t, ok)
	_, hasSnake := searchTool["google_search"]
	_, hasCamel := searchTool["googleSearch"]
	require.True(t, hasSnake)
	require.False(t, hasCamel)
	_, hasFuncDecl := searchTool["functionDeclarations"]
	require.False(t, hasFuncDecl)
}

func TestConvertClaudeMessagesToGeminiGenerateContent_AddsThoughtSignatureForToolUse(t *testing.T) {
	claudeReq := map[string]any{
		"model":      "claude-haiku-4-5-20251001",
		"max_tokens": 10,
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "hi"},
				},
			},
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{"type": "text", "text": "ok"},
					map[string]any{
						"type":  "tool_use",
						"id":    "toolu_123",
						"name":  "default_api:write_file",
						"input": map[string]any{"path": "a.txt", "content": "x"},
						// no signature on purpose
					},
				},
			},
		},
		"tools": []any{
			map[string]any{
				"name":        "default_api:write_file",
				"description": "write file",
				"input_schema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"path": map[string]any{"type": "string"}},
				},
			},
		},
	}
	b, _ := json.Marshal(claudeReq)

	out, err := convertClaudeMessagesToGeminiGenerateContent(b)
	if err != nil {
		t.Fatalf("convert failed: %v", err)
	}
	s := string(out)
	if !strings.Contains(s, "\"functionCall\"") {
		t.Fatalf("expected functionCall in output, got: %s", s)
	}
	if !strings.Contains(s, "\"thoughtSignature\":\""+geminiDummyThoughtSignature+"\"") {
		t.Fatalf("expected injected thoughtSignature %q, got: %s", geminiDummyThoughtSignature, s)
	}
}

func TestEnsureGeminiFunctionCallThoughtSignatures_InsertsWhenMissing(t *testing.T) {
	geminiReq := map[string]any{
		"contents": []any{
			map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{
						"functionCall": map[string]any{
							"name": "default_api:write_file",
							"args": map[string]any{"path": "a.txt"},
						},
					},
				},
			},
		},
	}
	b, _ := json.Marshal(geminiReq)
	out := ensureGeminiFunctionCallThoughtSignatures(b)
	s := string(out)
	if !strings.Contains(s, "\"thoughtSignature\":\""+geminiDummyThoughtSignature+"\"") {
		t.Fatalf("expected injected thoughtSignature %q, got: %s", geminiDummyThoughtSignature, s)
	}
}

// TestUnwrapGeminiResponse 测试 unwrapGeminiResponse 的各种输入场景
// 关键区别：只有 response 为 JSON 对象/数组时才解包
func TestUnwrapGeminiResponse(t *testing.T) {
	// 构造 >50KB 的大型 JSON 对象
	largePadding := strings.Repeat("x", 50*1024)
	largeInput := []byte(fmt.Sprintf(`{"response":{"id":"big","pad":"%s"}}`, largePadding))
	largeExpected := fmt.Sprintf(`{"id":"big","pad":"%s"}`, largePadding)

	tests := []struct {
		name     string
		input    []byte
		expected string
		wantErr  bool
	}{
		{
			name:     "正常 response 包装（JSON 对象）",
			input:    []byte(`{"response":{"key":"val"}}`),
			expected: `{"key":"val"}`,
		},
		{
			name:     "无包装直接返回",
			input:    []byte(`{"key":"val"}`),
			expected: `{"key":"val"}`,
		},
		{
			name:     "空 JSON",
			input:    []byte(`{}`),
			expected: `{}`,
		},
		{
			name:     "null response 返回原始 body",
			input:    []byte(`{"response":null}`),
			expected: `{"response":null}`,
		},
		{
			name:     "非法 JSON 返回原始 body",
			input:    []byte(`not json`),
			expected: `not json`,
		},
		{
			name:     "response 为基础类型 string 返回原始 body",
			input:    []byte(`{"response":"hello"}`),
			expected: `{"response":"hello"}`,
		},
		{
			name:     "嵌套 response 只解一层",
			input:    []byte(`{"response":{"response":{"inner":true}}}`),
			expected: `{"response":{"inner":true}}`,
		},
		{
			name:     "大型 JSON >50KB",
			input:    largeInput,
			expected: largeExpected,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := unwrapGeminiResponse(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.expected, strings.TrimSpace(string(got)))
		})
	}
}

// ---------------------------------------------------------------------------
// Task 8.1 — extractGeminiUsage 测试
// ---------------------------------------------------------------------------

func TestExtractGeminiUsage(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantNil   bool
		wantUsage *ClaudeUsage
	}{
		{
			name:    "完整 usageMetadata",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":50,"cachedContentTokenCount":20}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          80,
				OutputTokens:         50,
				CacheReadInputTokens: 20,
			},
		},
		{
			name:    "包含 thoughtsTokenCount",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"thoughtsTokenCount":50}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          100,
				OutputTokens:         70,
				CacheReadInputTokens: 0,
			},
		},
		{
			name:    "包含 thoughtsTokenCount 与缓存",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":20,"cachedContentTokenCount":30,"thoughtsTokenCount":50}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          70,
				OutputTokens:         70,
				CacheReadInputTokens: 30,
			},
		},
		{
			name:    "缺失 cachedContentTokenCount",
			input:   `{"usageMetadata":{"promptTokenCount":100,"candidatesTokenCount":50}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          100,
				OutputTokens:         50,
				CacheReadInputTokens: 0,
			},
		},
		{
			name:    "prompt 被拦截只报 cachedContentTokenCount — input 下限为 0",
			input:   `{"promptFeedback":{"blockReason":"PROHIBITED_CONTENT"},"usageMetadata":{"cachedContentTokenCount":12980}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          0,
				OutputTokens:         0,
				CacheReadInputTokens: 12980,
			},
		},
		{
			name:    "无 usageMetadata",
			input:   `{"candidates":[]}`,
			wantNil: true,
		},
		{
			// gjson 对 null 返回 Exists()=true，因此函数不会返回 nil，
			// 而是返回全零的 ClaudeUsage。
			name:    "null usageMetadata — gjson Exists 为 true",
			input:   `{"usageMetadata":null}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          0,
				OutputTokens:         0,
				CacheReadInputTokens: 0,
			},
		},
		{
			name:    "零值字段",
			input:   `{"usageMetadata":{"promptTokenCount":0,"candidatesTokenCount":0,"cachedContentTokenCount":0}}`,
			wantNil: false,
			wantUsage: &ClaudeUsage{
				InputTokens:          0,
				OutputTokens:         0,
				CacheReadInputTokens: 0,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractGeminiUsage([]byte(tt.input))
			if tt.wantNil {
				if got != nil {
					t.Fatalf("期望返回 nil，实际返回 %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("期望返回非 nil，实际返回 nil")
				return
			}
			if got.InputTokens != tt.wantUsage.InputTokens {
				t.Errorf("InputTokens: 期望 %d，实际 %d", tt.wantUsage.InputTokens, got.InputTokens)
			}
			if got.OutputTokens != tt.wantUsage.OutputTokens {
				t.Errorf("OutputTokens: 期望 %d，实际 %d", tt.wantUsage.OutputTokens, got.OutputTokens)
			}
			if got.CacheReadInputTokens != tt.wantUsage.CacheReadInputTokens {
				t.Errorf("CacheReadInputTokens: 期望 %d，实际 %d", tt.wantUsage.CacheReadInputTokens, got.CacheReadInputTokens)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Task 8.2 — estimateGeminiCountTokens 测试
// ---------------------------------------------------------------------------

func TestEstimateGeminiCountTokens(t *testing.T) {
	tests := []struct {
		name      string
		input     string
		wantGt0   bool // 期望结果 > 0
		wantExact *int // 如果非 nil，期望精确匹配
	}{
		{
			name: "含 systemInstruction 和 contents",
			input: `{
				"systemInstruction":{"parts":[{"text":"You are a helpful assistant."}]},
				"contents":[{"parts":[{"text":"Hello, how are you?"}]}]
			}`,
			wantGt0: true,
		},
		{
			name: "仅 contents，无 systemInstruction",
			input: `{
				"contents":[{"parts":[{"text":"Hello, how are you?"}]}]
			}`,
			wantGt0: true,
		},
		{
			name:      "空 parts",
			input:     `{"contents":[{"parts":[]}]}`,
			wantGt0:   false,
			wantExact: intPtr(0),
		},
		{
			name:      "非文本 parts（inlineData）",
			input:     `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png"}}]}]}`,
			wantGt0:   false,
			wantExact: intPtr(0),
		},
		{
			name:      "空白文本",
			input:     `{"contents":[{"parts":[{"text":"   "}]}]}`,
			wantGt0:   false,
			wantExact: intPtr(0),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := estimateGeminiCountTokens([]byte(tt.input))
			if tt.wantExact != nil {
				if got != *tt.wantExact {
					t.Errorf("期望精确值 %d，实际 %d", *tt.wantExact, got)
				}
				return
			}
			if tt.wantGt0 && got <= 0 {
				t.Errorf("期望返回 > 0，实际 %d", got)
			}
			if !tt.wantGt0 && got != 0 {
				t.Errorf("期望返回 0，实际 %d", got)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// Task 8.3 — ParseGeminiRateLimitResetTime 测试
// ---------------------------------------------------------------------------

func TestParseGeminiRateLimitResetTime(t *testing.T) {
	tests := []struct {
		name        string
		input       string
		wantNil     bool
		approxDelta int64 // 预期的 (返回值 - now) 大约是多少秒
	}{
		{
			name:        "正常 quotaResetDelay",
			input:       `{"error":{"details":[{"metadata":{"quotaResetDelay":"12.345s"}}]}}`,
			wantNil:     false,
			approxDelta: 13, // 向上取整 12.345 -> 13
		},
		{
			name:        "daily quota",
			input:       `{"error":{"message":"quota per day exceeded"}}`,
			wantNil:     false,
			approxDelta: -1, // 不检查精确 delta，仅检查非 nil
		},
		{
			name:    "无 details 且无 regex 匹配",
			input:   `{"error":{"message":"rate limit"}}`,
			wantNil: true,
		},
		{
			name:        "regex 回退匹配",
			input:       `Please retry in 30s`,
			wantNil:     false,
			approxDelta: 30,
		},
		{
			name:    "完全无匹配",
			input:   `{"error":{"code":429}}`,
			wantNil: true,
		},
		{
			name:        "非法 JSON 但 regex 回退仍工作",
			input:       `not json but Please retry in 10s`,
			wantNil:     false,
			approxDelta: 10,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Now().Unix()
			got := ParseGeminiRateLimitResetTime([]byte(tt.input))

			if tt.wantNil {
				if got != nil {
					t.Fatalf("期望返回 nil，实际返回 %d", *got)
				}
				return
			}

			if got == nil {
				t.Fatalf("期望返回非 nil，实际返回 nil")
			}

			// approxDelta == -1 表示只检查非 nil，不检查具体值（如 daily quota 场景）
			if tt.approxDelta == -1 {
				// 仅验证返回的时间戳在合理范围内（未来的某个时间）
				if *got < now {
					t.Errorf("期望返回的时间戳 >= now(%d)，实际 %d", now, *got)
				}
				return
			}

			// 使用 +/-2 秒容差进行范围检查
			delta := *got - now
			if delta < tt.approxDelta-2 || delta > tt.approxDelta+2 {
				t.Errorf("期望 delta 约为 %d 秒（+/-2），实际 delta = %d 秒（返回值=%d, now=%d）",
					tt.approxDelta, delta, *got, now)
			}
		})
	}
}

func TestCleanToolSchema_NormalizesGeminiUnsupportedSchemaFields(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"$defs": map[string]any{
			"unused": map[string]any{"type": "string"},
		},
		"definitions": map[string]any{
			"legacy": map[string]any{"type": "number"},
		},
		"properties": map[string]any{
			"path": map[string]any{
				"type": []any{"string", "null"},
			},
			"count": map[string]any{
				"type": []any{"null", "integer"},
			},
			"empty": map[string]any{
				"type": []any{"null"},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.Equal(t, "OBJECT", cleaned["type"])
	require.NotContains(t, cleaned, "$defs")
	require.NotContains(t, cleaned, "definitions")

	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)

	pathSchema, ok := properties["path"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "STRING", pathSchema["type"])

	countSchema, ok := properties["count"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "INTEGER", countSchema["type"])

	emptySchema, ok := properties["empty"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, emptySchema, "type")
}

func TestCleanToolSchema_ConvertsNestedIntegerExclusiveMinimum(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"counts": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":             "integer",
					"exclusiveMinimum": float64(0),
				},
			},
			"strict": map[string]any{
				"type":             "integer",
				"exclusiveMinimum": 0,
				"minimum":          5,
			},
			"weak": map[string]any{
				"type":             "integer",
				"exclusiveMinimum": 2,
				"minimum":          1,
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	counts, ok := properties["counts"].(map[string]any)
	require.True(t, ok)
	items, ok := counts["items"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, items, "exclusiveMinimum")
	require.Equal(t, float64(1), items["minimum"])

	strict, ok := properties["strict"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, strict, "exclusiveMinimum")
	require.Equal(t, 5, strict["minimum"])

	weak, ok := properties["weak"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, weak, "exclusiveMinimum")
	require.Equal(t, 3, weak["minimum"])
}

func TestCleanToolSchema_DropsAmbiguousExclusiveMinimumWithoutConversion(t *testing.T) {
	for name, schema := range map[string]map[string]any{
		"number schema": {
			"type":             "number",
			"exclusiveMinimum": 0,
		},
		"fractional integer bound": {
			"type":             "integer",
			"exclusiveMinimum": 0.5,
		},
	} {
		t.Run(name, func(t *testing.T) {
			cleaned, ok := cleanToolSchema(schema).(map[string]any)
			require.True(t, ok)
			require.NotContains(t, cleaned, "exclusiveMinimum")
			require.NotContains(t, cleaned, "minimum")
		})
	}
}

func TestCleanToolSchema_RemovesNestedDeprecatedAndNormalizesMixedScalarEnum(t *testing.T) {
	schema := map[string]any{
		"anyOf": []any{
			map[string]any{
				"type":       "string",
				"deprecated": true,
			},
			map[string]any{
				"enum": []any{"enabled", false, float64(1), nil},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	anyOf, ok := cleaned["anyOf"].([]any)
	require.True(t, ok)
	require.Len(t, anyOf, 2)

	deprecatedSchema, ok := anyOf[0].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, deprecatedSchema, "deprecated")

	enumSchema, ok := anyOf[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"enabled", "false", "1", "null"}, enumSchema["enum"])
}

func TestCleanToolSchema_DropsEnumWithNonScalarValue(t *testing.T) {
	schema := map[string]any{
		"enum": []any{"valid", map[string]any{"invalid": true}},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.NotContains(t, cleaned, "enum")
}

func TestCleanToolSchema_PreservesSchemaKeywordNamedProperties(t *testing.T) {
	schema := map[string]any{
		"type":     "object",
		"examples": []any{"root example"},
		"properties": map[string]any{
			"const": map[string]any{
				"type":  "string",
				"const": "property const",
			},
			"enum": map[string]any{
				"type":  "string",
				"const": "property enum",
			},
			"examples": map[string]any{
				"type": "string",
			},
			"type": map[string]any{
				"type": "string",
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.NotContains(t, cleaned, "examples")

	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, properties, "const")
	require.Contains(t, properties, "enum")
	require.Contains(t, properties, "examples")
	require.Contains(t, properties, "type")

	constSchema, ok := properties["const"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"property const"}, constSchema["enum"])

	enumPropertySchema, ok := properties["enum"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"property enum"}, enumPropertySchema["enum"])
}

func TestCleanToolSchema_NormalizesConstAndExamplesAtNestedSchemaNodes(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"values": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type":     "string",
					"examples": []any{"item example"},
					"anyOf": []any{
						map[string]any{"type": "string", "const": "a"},
						map[string]any{"type": "string", "examples": []any{"branch example"}},
					},
				},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	values, ok := properties["values"].(map[string]any)
	require.True(t, ok)
	items, ok := values["items"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, items, "examples")
	anyOf, ok := items["anyOf"].([]any)
	require.True(t, ok)
	require.Len(t, anyOf, 2)
	firstBranch, ok := anyOf[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"a"}, firstBranch["enum"])
	secondBranch, ok := anyOf[1].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, secondBranch, "examples")
}

func TestCleanToolSchema_TraversesRetainedSchemaValuedKeywords(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"additionalItems": map[string]any{
			"type":     "string",
			"const":    "additional",
			"examples": []any{"additional example"},
		},
		"unevaluatedItems": map[string]any{
			"type":     "string",
			"const":    "unevaluated item",
			"examples": []any{"item example"},
		},
		"unevaluatedProperties": map[string]any{
			"type":     "string",
			"const":    "unevaluated property",
			"examples": []any{"property example"},
		},
		"dependencies": map[string]any{
			"schema dependency": map[string]any{
				"type":     "string",
				"const":    "dependency",
				"examples": []any{"dependency example"},
			},
			"required dependency": []any{"first", "second"},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	expectedEnums := map[string][]any{
		"additionalItems":       {"additional"},
		"unevaluatedItems":      {"unevaluated item"},
		"unevaluatedProperties": {"unevaluated property"},
	}
	for keyword, expectedEnum := range expectedEnums {
		child, ok := cleaned[keyword].(map[string]any)
		require.True(t, ok)
		require.Equal(t, expectedEnum, child["enum"])
		require.NotContains(t, child, "const")
		require.NotContains(t, child, "examples")
	}

	dependencies, ok := cleaned["dependencies"].(map[string]any)
	require.True(t, ok)
	dependencySchema, ok := dependencies["schema dependency"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"dependency"}, dependencySchema["enum"])
	require.NotContains(t, dependencySchema, "const")
	require.NotContains(t, dependencySchema, "examples")
	require.Equal(t, []any{"first", "second"}, dependencies["required dependency"])
}

func TestCleanToolSchema_IntersectsStringConstWithEnum(t *testing.T) {
	tests := []struct {
		name       string
		constValue string
		enum       []any
		expected   []any
	}{
		{name: "matching", constValue: "browser", enum: []any{"browser", "shell"}, expected: []any{"browser"}},
		{name: "contradictory", constValue: "browser", enum: []any{"shell"}, expected: []any{}},
		{name: "numeric string collision", constValue: "7", enum: []any{float64(7)}, expected: []any{}},
		{name: "empty string", constValue: "", enum: []any{"", "shell"}, expected: []any{""}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			schema := map[string]any{
				"type":  "string",
				"const": test.constValue,
				"enum":  test.enum,
			}

			cleaned, ok := cleanToolSchema(schema).(map[string]any)
			require.True(t, ok)
			require.NotContains(t, cleaned, "const")
			require.Equal(t, test.expected, cleaned["enum"])
		})
	}

	cleaned, ok := cleanToolSchema(map[string]any{"const": "browser"}).(map[string]any)
	require.True(t, ok)
	require.Equal(t, "STRING", cleaned["type"])
	require.Equal(t, []any{"browser"}, cleaned["enum"])
}

func TestCleanToolSchema_DropsNonStringConstWithoutInferringType(t *testing.T) {
	for _, constValue := range []any{true, float64(7), map[string]any{"value": "x"}} {
		cleaned, ok := cleanToolSchema(map[string]any{"const": constValue}).(map[string]any)
		require.True(t, ok)
		require.NotContains(t, cleaned, "const")
		require.NotContains(t, cleaned, "type")
		require.NotContains(t, cleaned, "enum")
	}
}

func TestCleanToolSchema_DropsNonStringConstAndRetainsExistingTypeAndEnum(t *testing.T) {
	schema := map[string]any{
		"type":  "integer",
		"const": float64(7),
		"enum":  []any{float64(8)},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	require.NotContains(t, cleaned, "const")
	require.Equal(t, "INTEGER", cleaned["type"])
	require.Equal(t, []any{"8"}, cleaned["enum"])
}

func TestCleanToolSchema_PreservesNestedOneOfCombinator(t *testing.T) {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"value": map[string]any{
				"oneOf": []any{
					map[string]any{"const": "a"},
					map[string]any{"type": "string", "const": "b"},
				},
			},
		},
	}

	cleaned, ok := cleanToolSchema(schema).(map[string]any)
	require.True(t, ok)
	properties, ok := cleaned["properties"].(map[string]any)
	require.True(t, ok)
	valueSchema, ok := properties["value"].(map[string]any)
	require.True(t, ok)
	oneOf, ok := valueSchema["oneOf"].([]any)
	require.True(t, ok)
	require.Len(t, oneOf, 2)
	firstBranch, ok := oneOf[0].(map[string]any)
	require.True(t, ok)
	secondBranch, ok := oneOf[1].(map[string]any)
	require.True(t, ok)
	require.Equal(t, []any{"a"}, firstBranch["enum"])
	require.Equal(t, []any{"b"}, secondBranch["enum"])
}

func TestConvertClaudeMessagesToGeminiGenerateContent_ExtractsToolResultImages(t *testing.T) {
	claudeReq := map[string]any{
		"messages": []any{
			map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type": "tool_use",
						"id":   "toolu_123",
						"name": "inspect",
						"input": map[string]any{
							"path": "image.png",
						},
					},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "toolu_123",
						"content": []any{
							map[string]any{"type": "text", "text": "found it"},
							map[string]any{
								"type": "image",
								"source": map[string]any{
									"type":       "base64",
									"media_type": "image/png",
									"data":       "aGVsbG8=",
								},
							},
						},
					},
					map[string]any{
						"type":        "tool_result",
						"tool_use_id": "toolu_123",
						"content": []any{
							map[string]any{
								"type": "image",
								"source": map[string]any{
									"type":       "base64",
									"media_type": "image/jpeg",
									"data":       "d29ybGQ=",
								},
							},
						},
					},
				},
			},
		},
	}
	body, err := json.Marshal(claudeReq)
	require.NoError(t, err)

	converted, err := convertClaudeMessagesToGeminiGenerateContent(body)
	require.NoError(t, err)

	var geminiReq map[string]any
	require.NoError(t, json.Unmarshal(converted, &geminiReq))
	contents := geminiReq["contents"].([]any)
	parts := contents[1].(map[string]any)["parts"].([]any)
	require.Len(t, parts, 4)

	firstResponse := parts[0].(map[string]any)["functionResponse"].(map[string]any)
	require.Equal(t, "inspect", firstResponse["name"])
	require.Equal(t, "found it", firstResponse["response"].(map[string]any)["content"])
	secondResponse := parts[1].(map[string]any)["functionResponse"].(map[string]any)
	require.Equal(t, "[image attached below]", secondResponse["response"].(map[string]any)["content"])

	firstImage := parts[2].(map[string]any)["inlineData"].(map[string]any)
	require.Equal(t, "image/png", firstImage["mimeType"])
	require.Equal(t, "aGVsbG8=", firstImage["data"])
	secondImage := parts[3].(map[string]any)["inlineData"].(map[string]any)
	require.Equal(t, "image/jpeg", secondImage["mimeType"])
	require.Equal(t, "d29ybGQ=", secondImage["data"])
}

func TestGeminiForwardAsChatCompletions_FunctionNamedWebSearchStaysClientSide(t *testing.T) {
	gin.SetMode(gin.TestMode)

	httpStub := &geminiCompatHTTPUpstreamStub{
		response: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"candidates":[{"content":{"parts":[{"text":"hello"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":2,"candidatesTokenCount":1}}`,
			)),
		},
	}
	svc := &GeminiMessagesCompatService{
		httpUpstream: httpStub,
		cfg:          &config.Config{},
	}
	account := &Account{
		ID:       103,
		Platform: PlatformGemini,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key": "gemini-api-key",
		},
		Concurrency: 1,
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	body := []byte(`{
		"model":"gemini-3.6-flash-high",
		"messages":[{"role":"user","content":"search and read"}],
		"tools":[
			{"type":"function","function":{"name":"web_search","description":"Search through the Hermes client","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}}},
			{"type":"function","function":{"name":"read_file","description":"Read a local file","parameters":{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}}}
		]
	}`)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))

	result, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, httpStub.lastReq)

	postedBody, err := io.ReadAll(httpStub.lastReq.Body)
	require.NoError(t, err)

	var posted map[string]any
	require.NoError(t, json.Unmarshal(postedBody, &posted))
	tools, ok := posted["tools"].([]any)
	require.True(t, ok)
	require.Len(t, tools, 1, "Chat Completions function tools must not be promoted to Gemini built-ins by name")

	functionTool, ok := tools[0].(map[string]any)
	require.True(t, ok)
	functionDecls, ok := functionTool["functionDeclarations"].([]any)
	require.True(t, ok)
	require.Len(t, functionDecls, 2)
	require.Equal(t, "web_search", functionDecls[0].(map[string]any)["name"])
	require.Equal(t, "read_file", functionDecls[1].(map[string]any)["name"])
	require.NotContains(t, functionTool, "googleSearch")
	require.NotContains(t, functionTool, "google_search")
}

// TestConvertClaudeToolsToGeminiTools_CustomType 测试custom类型工具转换

// TestGeminiMessagesHandleStreamingResponse_ClosesToolBlockBeforeText guards the
// tool→text ordering in the Gemini→Anthropic (messages) streaming bridge. When
// Gemini emits a functionCall part followed by a text part, the tool_use content
// block must be closed before the text block opens; otherwise the Anthropic SSE
// stream contains overlapping content blocks. The chat-completions sibling
// already enforces this via closeOpenTool().
func TestGeminiMessagesHandleStreamingResponse_ClosesToolBlockBeforeText(t *testing.T) {
	gin.SetMode(gin.TestMode)

	upstreamBody := `data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]}}]}` + "\n\n" +
		`data: {"candidates":[{"content":{"parts":[{"text":"All done."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3}}` + "\n\n" +
		"data: [DONE]\n\n"

	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(upstreamBody)),
	}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)

	svc := &GeminiMessagesCompatService{}
	result, err := svc.handleStreamingResponse(c, resp, time.Now(), "claude-3-5-sonnet")
	require.NoError(t, err)
	require.NotNil(t, result)

	events := parseAnthropicContentBlockEvents(t, rec.Body.String())

	// Anthropic allows at most one content block open at a time: every
	// content_block_start must be matched by a content_block_stop before the
	// next start. Replay the lifecycle and assert there is no overlap.
	open := -1
	blockTypes := map[int]string{}
	textStarted := false
	toolClosed := false
	toolClosedBeforeText := false
	for _, ev := range events {
		switch ev.event {
		case "content_block_start":
			require.Equalf(t, -1, open,
				"content block %d opened while block %d was still open (overlapping blocks)", ev.index, open)
			open = ev.index
			blockTypes[ev.index] = ev.blockType
			if ev.blockType == "text" {
				textStarted = true
				if toolClosed {
					toolClosedBeforeText = true
				}
			}
		case "content_block_stop":
			require.Equalf(t, open, ev.index,
				"content_block_stop index %d does not match the open block %d", ev.index, open)
			if blockTypes[ev.index] == "tool_use" {
				toolClosed = true
			}
			open = -1
		}
	}

	require.True(t, textStarted, "expected a text content block to be emitted after the tool call")
	require.True(t, toolClosedBeforeText, "tool_use block must be closed before the text block starts")
	require.Equal(t, -1, open, "stream ended with a content block still open")
}

func TestGeminiMessagesHandleStreamingResponse_ClosesTextAndThinkingBlocksBeforeToolUse(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name         string
		upstream     string
		wantTokens   []string
		wantPrevStop string
	}{
		{
			name: "text_then_tool",
			upstream: `data: {"candidates":[{"content":{"parts":[{"text":"Let me check."}]}}]}` + "\n\n" +
				`data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]},"finishReason":"STOP"}]}` + "\n\n" +
				"data: [DONE]\n\n",
			wantTokens: []string{
				"start:text",
				"delta:text_delta:Let me check.",
				"stop:text",
				"start:tool_use:get_weather",
				`delta:input_json_delta:{"city":"SF"}`,
				"stop:tool_use",
			},
			wantPrevStop: "stop:text",
		},
		{
			name: "thinking_then_tool",
			upstream: `data: {"candidates":[{"content":{"parts":[{"text":"Weighing options","thought":true}]}}]}` + "\n\n" +
				`data: {"candidates":[{"content":{"parts":[{"functionCall":{"name":"get_weather","args":{"city":"SF"}}}]},"finishReason":"STOP"}]}` + "\n\n" +
				"data: [DONE]\n\n",
			wantTokens: []string{
				"start:thinking",
				"delta:thinking_delta:Weighing options",
				"stop:thinking",
				"start:tool_use:get_weather",
				`delta:input_json_delta:{"city":"SF"}`,
				"stop:tool_use",
			},
			wantPrevStop: "stop:thinking",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(tc.upstream)),
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)

			svc := &GeminiMessagesCompatService{}
			result, err := svc.handleStreamingResponse(c, resp, time.Now(), "claude-3-5-sonnet")
			require.NoError(t, err)
			require.NotNil(t, result)

			tokens := geminiMessagesStreamLifecycleTokens(t, rec.Body.String())
			require.Equal(t, tc.wantTokens, tokens)

			// tool_use must start only when the immediately preceding block is closed.
			for i, tok := range tokens {
				if tok == "start:tool_use:get_weather" {
					require.Greater(t, i, 0)
					require.Equal(t, tc.wantPrevStop, tokens[i-1], "previous block must be closed before tool_use starts")
				}
			}
		})
	}
}

// geminiMessagesStreamLifecycleTokens replays an Anthropic SSE stream into an ordered
// list of "start:<type>", "delta:<delta_type>:<payload>" and "stop:<type>" tokens.
// It fails the test on overlapping blocks or on a stop that does not match the open block.
func geminiMessagesStreamLifecycleTokens(t *testing.T, raw string) []string {
	t.Helper()
	var tokens []string
	openIndex := -1
	openType := ""
	for _, chunk := range strings.Split(raw, "\n\n") {
		var eventName, dataLine string
		for _, line := range strings.Split(chunk, "\n") {
			switch {
			case strings.HasPrefix(line, "event:"):
				eventName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			case strings.HasPrefix(line, "data:"):
				dataLine = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			}
		}
		switch eventName {
		case "content_block_start":
			var payload struct {
				Index        int `json:"index"`
				ContentBlock struct {
					Type string `json:"type"`
					Name string `json:"name"`
				} `json:"content_block"`
			}
			require.NoError(t, json.Unmarshal([]byte(dataLine), &payload))
			require.Equalf(t, -1, openIndex, "content block %d opened while block %d was still open", payload.Index, openIndex)
			openIndex = payload.Index
			openType = payload.ContentBlock.Type
			if payload.ContentBlock.Type == "tool_use" {
				tokens = append(tokens, "start:tool_use:"+payload.ContentBlock.Name)
			} else {
				tokens = append(tokens, "start:"+payload.ContentBlock.Type)
			}
		case "content_block_delta":
			var payload struct {
				Index int `json:"index"`
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					PartialJSON string `json:"partial_json"`
				} `json:"delta"`
			}
			require.NoError(t, json.Unmarshal([]byte(dataLine), &payload))
			require.Equal(t, openIndex, payload.Index, "delta must target the open block")
			switch payload.Delta.Type {
			case "text_delta":
				tokens = append(tokens, "delta:text_delta:"+payload.Delta.Text)
			case "thinking_delta":
				tokens = append(tokens, "delta:thinking_delta:"+payload.Delta.Thinking)
			case "input_json_delta":
				tokens = append(tokens, "delta:input_json_delta:"+payload.Delta.PartialJSON)
			default:
				t.Fatalf("unexpected delta type %q", payload.Delta.Type)
			}
		case "content_block_stop":
			var payload struct {
				Index int `json:"index"`
			}
			require.NoError(t, json.Unmarshal([]byte(dataLine), &payload))
			require.Equal(t, openIndex, payload.Index, "content_block_stop must match the open block")
			tokens = append(tokens, "stop:"+openType)
			openIndex = -1
			openType = ""
		}
	}
	require.Equal(t, -1, openIndex, "stream ended with a content block still open")
	return tokens
}
