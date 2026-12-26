//go:build unit

package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func decodeMonitorRequestBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	defer func() { _ = r.Body.Close() }()
	var parsed map[string]any
	require.NoError(t, json.NewDecoder(r.Body).Decode(&parsed))
	return parsed
}

// TestValidateMonitorEndpoint_BasePath 覆盖 V09-AC229：
// 合法 https base URL 允许 path 前缀，userinfo/query/fragment/http/内网一律拒绝。
func TestValidateMonitorEndpoint_BasePath(t *testing.T) {
	for _, endpoint := range []string{
		"https://8.8.8.8",
		"https://8.8.8.8/anthropic",
		"https://8.8.8.8/anthropic/",
		"https://8.8.8.8/anthropic/v1",
		"https://8.8.8.8/tenant%2Fone/anthropic",
	} {
		t.Run(endpoint, func(t *testing.T) {
			require.NoError(t, validateEndpoint(endpoint))
		})
	}

	for _, tc := range []struct {
		endpoint string
		want     error
	}{
		{"http://8.8.8.8/anthropic", ErrChannelMonitorEndpointScheme},
		{"https://8.8.8.8/anthropic?key=secret", ErrChannelMonitorEndpointPath},
		{"https://8.8.8.8/anthropic#fragment", ErrChannelMonitorEndpointPath},
		{"https://user:pass@8.8.8.8/anthropic", ErrChannelMonitorEndpointPath},
		{"https://user@8.8.8.8", ErrChannelMonitorEndpointPath},
		{"https://127.0.0.1/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://10.0.0.1/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://169.254.169.254/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://[::1]/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https://[fd00::1]/anthropic", ErrChannelMonitorEndpointPrivate},
		{"https:///anthropic", ErrChannelMonitorInvalidEndpoint},
	} {
		t.Run(tc.endpoint, func(t *testing.T) {
			require.ErrorIs(t, validateEndpoint(tc.endpoint), tc.want)
		})
	}
}

// TestJoinMonitorURL_DoesNotMatchHostOrEncodedSlash 覆盖 base 路径前缀拼接：
// 不把 hostname 当路径，也不把编码斜杠当作可去重的前缀。
func TestJoinMonitorURL_DoesNotMatchHostOrEncodedSlash(t *testing.T) {
	require.Equal(t, "https://v1/v1/messages", joinURL("https://v1", "/v1/messages"))
	require.Equal(t, "https://relay.example/tenant%2Fv1/v1/messages",
		joinURL("https://relay.example/tenant%2Fv1", "/v1/messages"))
	require.Equal(t, "https://relay.example/v1/chat/completions",
		joinURL("https://relay.example/v1", "/v1/chat/completions"))
	require.Equal(t, "https://relay.example/v1/chat/completions",
		joinURL("https://relay.example/v1/", "/v1/chat/completions"))
	// 版本前缀相似但不是同段（/v10 vs /v1）必须继续追加。
	require.Equal(t, "https://relay.example/v10/v1/messages",
		joinURL("https://relay.example/v10", "/v1/messages"))
}

// TestNormalizeMonitorEndpoint_PreservesBasePath 覆盖 V09-AC229：
// 归一化只裁空白与末尾斜杠，保留路径前缀。
func TestNormalizeMonitorEndpoint_PreservesBasePath(t *testing.T) {
	require.Equal(t, "https://api.deepseek.com/anthropic",
		normalizeEndpoint("  https://api.deepseek.com/anthropic/  "))
	require.Equal(t, "https://relay.example/tenant%2Fone/anthropic/v1",
		normalizeEndpoint("https://relay.example/tenant%2Fone/anthropic/v1/"))
}

// useRealMonitorClient 让监控探测真实走一次本机 httptest server。
// handlerTransport 直接调用 handler，不经过网络栈，r.RequestURI 为空；
// 这里改用 server.Client()，才能断言真实请求路径。
func useRealMonitorClient(t *testing.T, server *httptest.Server) {
	t.Helper()
	orig := monitorHTTPClient
	client := server.Client()
	client.Timeout = 5 * time.Second
	monitorHTTPClient = client
	t.Cleanup(func() { monitorHTTPClient = orig })
}

// TestCallProvider_BasePath 覆盖「探测只拼一次 path」：每种 provider 带上游前缀时
// 实际请求路径必须只在末尾追加一次 API path。
func TestCallProvider_BasePath(t *testing.T) {
	requests := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.RequestURI
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)
	useRealMonitorClient(t, server)

	for _, tc := range []struct {
		name     string
		provider string
		apiMode  string
		basePath string
		wantPath string
	}{
		{"anthropic origin", MonitorProviderAnthropic, "", "", "/v1/messages"},
		{"anthropic prefix", MonitorProviderAnthropic, "", "/anthropic", "/anthropic/v1/messages"},
		{"anthropic trailing slash", MonitorProviderAnthropic, "", "/anthropic/", "/anthropic/v1/messages"},
		{"anthropic version", MonitorProviderAnthropic, "", "/anthropic/v1", "/anthropic/v1/messages"},
		{"version lookalike", MonitorProviderAnthropic, "", "/anthropic/v10", "/anthropic/v10/v1/messages"},
		{"encoded prefix", MonitorProviderAnthropic, "", "/tenant%2Fone/anthropic", "/tenant%2Fone/anthropic/v1/messages"},
		{"openai chat version", MonitorProviderOpenAI, "", "/relay/v1", "/relay/v1/chat/completions"},
		{"openai responses version", MonitorProviderOpenAI, MonitorAPIModeResponses, "/relay/v1", "/relay/v1/responses"},
		{"gemini version", MonitorProviderGemini, "", "/relay/v1beta", "/relay/v1beta/models/test-model:generateContent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, status, err := callProvider(context.Background(), tc.provider,
				server.URL+tc.basePath, "test-key", "test-model", "hello", &CheckOptions{APIMode: tc.apiMode})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, status)
			require.Equal(t, tc.wantPath, <-requests)
		})
	}
}

// TestCallProvider_GeminiBodyCarriesUserRole 覆盖 Gemini 探针 body 必须带显式 role。
func TestCallProvider_GeminiBodyCarriesUserRole(t *testing.T) {
	var captured map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured = decodeMonitorRequestBody(t, r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"parts":[{"text":"7"}]}}]}`))
	}))
	t.Cleanup(server.Close)
	useRealMonitorClient(t, server)

	text, _, status, err := callProvider(context.Background(), MonitorProviderGemini,
		server.URL, "gem-key", "gemini-3-flash", "3+4?", nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, "7", text)

	contents, ok := captured["contents"].([]any)
	require.True(t, ok)
	require.Len(t, contents, 1)
	first, ok := contents[0].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "user", first["role"])
}

// TestExtractAnthropicMonitorText_JoinsTextBlocks 覆盖 Anthropic 多 text block 抽取。
func TestExtractAnthropicMonitorText_JoinsTextBlocks(t *testing.T) {
	body := []byte(`{"content":[
		{"type":"thinking","thinking":"ignore me"},
		{"type":"text","text":" 7 "},
		{"type":"text","text":"done"}
	]}`)
	require.Equal(t, "7\ndone", extractAnthropicMonitorText(body))
	require.Equal(t, "", extractAnthropicMonitorText([]byte(`{"content":"no-array"}`)))
	require.Equal(t, "", extractAnthropicMonitorText([]byte(`{}`)))
}
