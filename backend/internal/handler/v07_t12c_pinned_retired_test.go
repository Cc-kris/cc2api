package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/httpclient"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// V07-T12C-FIX：pinned 固定账号成功分支必须先按分组账号池做退役模型过滤，
// 再用过滤后的 body 计算 ETag / 判定 304，和调度分支保持一致。
func TestCodexModelsPinnedAccountsFilterRetiredModelsBeforeETag(t *testing.T) {
	const fixtureURL = "https://v07-t12c-pinned-retired.invalid/backend-api/codex/models"
	const clientVersion = "0.144.0"

	// OAuth-only 分组：gpt-5.5 因订阅退役不可服务，必须从清单里过滤掉。
	account := oauthOnlyGPT55Account(9961)
	proxyID := int64(7441)
	account.ProxyID = &proxyID
	// 仅为隔离共享 HTTP client 的缓存键；fixture transport 不会真正拨号。
	account.Proxy = &service.Proxy{ID: proxyID, Protocol: "http", Host: "v07-t12c-pinned-retired-proxy.invalid", Port: 8080}
	client, err := httpclient.GetClient(httpclient.Options{
		ProxyURL:              account.Proxy.URL(),
		Timeout:               15 * time.Second,
		ResponseHeaderTimeout: 10 * time.Second,
	})
	require.NoError(t, err)
	originalTransport := client.Transport
	t.Cleanup(func() { client.Transport = originalTransport })
	t.Cleanup(service.SetChatGPTCodexModelsURLForTest(fixtureURL))
	client.Transport = codexManifestFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			defer func() { _ = r.Body.Close() }()
		}
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"models":[`+
			codexManifestTestEntry("gpt-5.5")+`,`+
			codexManifestTestEntry("gpt-5.4")+`]}`)
		return w.Result(), nil
	})

	cfg := &config.Config{RunMode: config.RunModeSimple}
	gatewayService := service.NewOpenAIGatewayService(
		codexModelsFailoverAccountRepo{accounts: []service.Account{account}},
		nil, nil, nil, nil, nil, nil, cfg, nil, nil, nil, nil, nil,
		nil,
		nil, nil, nil, nil, nil, nil, nil, nil,
	)
	handler := &OpenAIGatewayHandler{gatewayService: gatewayService, maxAccountSwitches: 3}
	group := &service.Group{
		ID:       89,
		Platform: service.PlatformOpenAI,
		CodexModelsManifestConfig: service.GroupCodexModelsManifestConfig{
			Enabled:    true,
			AccountIDs: []int64{account.ID},
		},
	}

	// 过滤前的 ETag：直接调用服务层拿到合并后的原始清单，确保用例里的
	// “过滤前 ETag” 与 handler 内部看到的一致。
	preFilter, _, err := gatewayService.FetchPinnedCodexModelsManifest(context.Background(), group, clientVersion)
	require.NoError(t, err)
	require.NotNil(t, preFilter)
	require.Contains(t, string(preFilter.Body), "gpt-5.5", "前置条件：上游清单包含已退役 slug")
	preFilterETag := preFilter.ETag
	require.NotEmpty(t, preFilterETag)

	// 1) 客户端响应不得包含已退役 slug。
	filtered := performCodexModelsRequestForGroup(t, handler, group, "")
	require.Equal(t, http.StatusOK, filtered.Code, filtered.Body.String())
	require.Equal(t, []string{"gpt-5.4"}, codexHandlerManifestSlugs(t, filtered))
	require.NotContains(t, filtered.Body.String(), "gpt-5.5")
	filteredETag := filtered.Header().Get("ETag")
	require.NotEmpty(t, filteredETag)
	require.NotEqual(t, preFilterETag, filteredETag, "过滤后 body 变化必须重算 ETag")

	// 2) If-None-Match 等于过滤后 ETag → 304 且 body 为空。
	notModified := performCodexModelsRequestForGroup(t, handler, group, filteredETag)
	require.Equal(t, http.StatusNotModified, notModified.Code, notModified.Body.String())
	require.Empty(t, notModified.Body.Bytes())

	// 3) If-None-Match 等于过滤前 ETag → 不得错误返回 304。
	stale := performCodexModelsRequestForGroup(t, handler, group, preFilterETag)
	require.Equal(t, http.StatusOK, stale.Code, "过滤前 ETag 不应命中 304；body=%s", stale.Body.String())
	require.Equal(t, []string{"gpt-5.4"}, codexHandlerManifestSlugs(t, stale))
	require.Equal(t, filteredETag, stale.Header().Get("ETag"))
}
