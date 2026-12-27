//go:build unit

package service

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

const testCatalogAggregatorPlatform = "test_catalog_aggregator"
const testCatalogAggregatorOfficialBase = "https://catalog-aggregator.example/provider/v1"
const testCatalogAggregatorAnthropicBase = "https://catalog-aggregator.example/provider"

const testModelProtocolCatalogSample = `{"object":"list","data":[
	{"id":"claude-sonnet-4-6","supported_endpoints":["/messages"]},
	{"id":"gpt-5.5","supported_endpoints":["/chat/completions","/responses"]},
	{"id":"deepseek/deepseek-v4-flash","supported_endpoints":["/chat/completions","/responses"]},
	{"id":"deepseek/deepseek-v4-flash-fast","supported_endpoints":["/chat/completions"]},
	{"id":"zai-org/GLM-5.3","supported_endpoints":["/chat/completions","/responses"]},
	{"id":"typesafe/jev","supported_endpoints":["/systemone"]},
	{"id":"no-endpoints"}
]}`

func registerTestProviderProfile(t *testing.T, profile *ProviderProfile) {
	t.Helper()
	prev, existed := providerProfiles[profile.Platform]
	providerProfiles[profile.Platform] = profile
	t.Cleanup(func() {
		if existed {
			providerProfiles[profile.Platform] = prev
		} else {
			delete(providerProfiles, profile.Platform)
		}
	})
}

func registerTestCatalogAggregatorProfile(t *testing.T) {
	t.Helper()
	registerTestProviderProfile(t, &ProviderProfile{
		Platform:         testCatalogAggregatorPlatform,
		DefaultMode:      AccountModePayG,
		Routing:          ProviderRoutingByModel,
		DefaultTestModel: "gpt-5.5",
		ModelCatalog:     true,
		Modes: map[string]ProviderEndpoints{
			AccountModePayG: {
				BaseURLs: map[string]string{
					APIProtocolChatCompletions: testCatalogAggregatorOfficialBase,
					APIProtocolResponses:       testCatalogAggregatorOfficialBase,
					APIProtocolAnthropic:       testCatalogAggregatorAnthropicBase,
				},
				ProtocolRules: []ProtocolRule{
					{Pattern: "claude-*", Protocol: APIProtocolAnthropic},
					{Pattern: "gpt-*", Protocol: APIProtocolResponses, Protocols: []string{APIProtocolResponses, APIProtocolChatCompletions}},
				},
			},
		},
	})
}

func testCatalogAggregatorAccount(id int64) *Account {
	return &Account{
		ID:          id,
		Name:        fmt.Sprintf("catalog-agg-%d", id),
		Platform:    testCatalogAggregatorPlatform,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key": "user_test_key",
		},
	}
}

func TestParseModelProtocolCatalog(t *testing.T) {
	models, err := parseModelProtocolCatalog([]byte(testModelProtocolCatalogSample))
	require.NoError(t, err)
	require.Equal(t, map[string][]string{
		"claude-sonnet-4-6":               {APIProtocolAnthropic},
		"gpt-5.5":                         {APIProtocolChatCompletions, APIProtocolResponses},
		"deepseek/deepseek-v4-flash":      {APIProtocolChatCompletions, APIProtocolResponses},
		"deepseek/deepseek-v4-flash-fast": {APIProtocolChatCompletions},
		"zai-org/glm-5.3":                 {APIProtocolChatCompletions, APIProtocolResponses},
	}, models)

	_, err = parseModelProtocolCatalog([]byte(`{"data":[{"id":"gpt-5"},{"id":"glm-5"}]}`))
	require.Error(t, err, "a plain /models without supported_endpoints is not a protocol catalog")
}

func TestModelProtocolCatalogLookupRefreshesInBackground(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var catalog modelProtocolCatalog
		const key = "https://catalog.example/v1/models#account=1"
		now := time.Now()
		models, err := parseModelProtocolCatalog([]byte(testModelProtocolCatalogSample))
		require.NoError(t, err)
		catalog.store(key, models, nil, now)
		var refreshes atomic.Int32
		refresh := func() { refreshes.Add(1) }

		require.Equal(t, []string{APIProtocolChatCompletions, APIProtocolResponses}, catalog.lookup(t.Context(), key, "ZAI-ORG/GLM-5.3", now, refresh))
		require.Nil(t, catalog.lookup(t.Context(), key, "unknown-model", now, refresh))
		require.Zero(t, refreshes.Load())

		// A stale catalog is returned immediately while one single-flight refresh runs in the background.
		time.Sleep(modelProtocolCatalogTTL)
		later := time.Now()
		require.NotNil(t, catalog.lookup(t.Context(), key, "gpt-5.5", later, refresh))
		require.Equal(t, later, time.Now(), "a stale result must not wait for refresh")
		synctest.Wait()
		require.EqualValues(t, 1, refreshes.Load())
		require.NotNil(t, catalog.lookup(t.Context(), key, "gpt-5.5", later, refresh))
		require.EqualValues(t, 1, refreshes.Load(), "concurrent stale reads share one refresh")

		// Failure preserves the previous snapshot and enters retry backoff for that key.
		catalog.store(key, nil, errors.New("boom"), later)
		require.NotNil(t, catalog.lookup(t.Context(), key, "gpt-5.5", later.Add(time.Minute), refresh))
		require.EqualValues(t, 1, refreshes.Load(), "failure backoff preserves the old catalog")
		require.NotNil(t, catalog.lookup(t.Context(), key, "gpt-5.5", later.Add(modelProtocolCatalogRetryBackoff), refresh))
		synctest.Wait()
		require.EqualValues(t, 2, refreshes.Load())
	})
}

func TestModelProtocolCatalogFirstLoadSharesWaitDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var catalog modelProtocolCatalog
		const key = "https://catalog.example/v1/models#account=2"
		models := map[string][]string{"gpt-5.5": {APIProtocolResponses}}
		release := make(chan struct{})
		var refreshes atomic.Int32
		refresh := func() {
			refreshes.Add(1)
			<-release
			catalog.store(key, models, nil, time.Now())
		}
		type result struct {
			protocols []string
			elapsed   time.Duration
		}
		first, second := make(chan result, 1), make(chan result, 1)
		lookup := func(done chan<- result) {
			start := time.Now()
			protocols := catalog.lookup(t.Context(), key, "gpt-5.5", start, refresh)
			done <- result{protocols, time.Since(start)}
		}
		start := time.Now()
		go lookup(first)
		synctest.Wait()
		time.Sleep(modelProtocolCatalogFirstLoadWait / 2)
		go lookup(second)
		synctest.Wait()
		time.Sleep(modelProtocolCatalogFirstLoadWait / 2)
		synctest.Wait()

		r1, r2 := <-first, <-second
		require.Nil(t, r1.protocols)
		require.Nil(t, r2.protocols)
		require.Equal(t, modelProtocolCatalogFirstLoadWait, r1.elapsed)
		require.Equal(t, modelProtocolCatalogFirstLoadWait/2, r2.elapsed, "a later caller waits only for the remaining shared window")
		require.Equal(t, modelProtocolCatalogFirstLoadWait, time.Since(start))
		require.Nil(t, catalog.lookup(t.Context(), key, "gpt-5.5", time.Now(), refresh))
		require.Equal(t, modelProtocolCatalogFirstLoadWait, time.Since(start), "later calls fall back immediately while the same refresh continues")
		require.EqualValues(t, 1, refreshes.Load())

		close(release)
		synctest.Wait()
		require.Equal(t, models["gpt-5.5"], catalog.lookup(t.Context(), key, "gpt-5.5", time.Now(), refresh), "a late successful refresh still populates the cache")
	})
}

func TestModelProtocolCatalogFirstLoadWaitsForRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const key = "https://catalog.example/v1/models#account=3"
		models, err := parseModelProtocolCatalog([]byte(testModelProtocolCatalogSample))
		require.NoError(t, err)
		var loaded modelProtocolCatalog
		release := make(chan struct{})
		result := make(chan []string, 1)
		go func() {
			result <- loaded.lookup(t.Context(), key, "gpt-5.5", time.Now(), func() {
				<-release
				loaded.store(key, models, nil, time.Now())
			})
		}()
		synctest.Wait()
		close(release)
		synctest.Wait()
		require.Equal(t, []string{APIProtocolChatCompletions, APIProtocolResponses}, <-result)

		var failing modelProtocolCatalog
		var refreshes atomic.Int32
		refresh := func() {
			refreshes.Add(1)
			failing.store(key, nil, errors.New("boom"), time.Now())
		}
		start := time.Now()
		require.Nil(t, failing.lookup(t.Context(), key, "gpt-5.5", start, refresh))
		require.Nil(t, failing.lookup(t.Context(), key, "gpt-5.5", start.Add(time.Minute), refresh))
		require.Equal(t, start, time.Now(), "a failed first load and its backoff must not hold requests")
		require.EqualValues(t, 1, refreshes.Load())
	})
}

func TestModelProtocolCatalogFirstLoadWaitRespondsToCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var catalog modelProtocolCatalog
		const key = "https://catalog.example/v1/models#account=4"
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		release := make(chan struct{})
		models := map[string][]string{"gpt-5.5": {APIProtocolResponses}}
		var refreshes atomic.Int32
		result := make(chan []string, 1)
		start := time.Now()
		go func() {
			result <- catalog.lookup(ctx, key, "gpt-5.5", start, func() {
				refreshes.Add(1)
				<-release
				catalog.store(key, models, nil, time.Now())
			})
		}()
		synctest.Wait()
		cancel()
		synctest.Wait()
		require.Nil(t, <-result)
		require.Equal(t, start, time.Now(), "cancellation releases the caller without waiting for the cold-start deadline")

		// Already-canceled context returns immediately without starting a refresh.
		canceledCtx, cancelNow := context.WithCancel(t.Context())
		cancelNow()
		require.Nil(t, catalog.lookup(canceledCtx, "https://other.example/v1/models#account=5", "gpt-5.5", start, func() {
			refreshes.Add(1)
		}))
		require.EqualValues(t, 1, refreshes.Load())

		// The caller's cancellation must not cancel the background refresh for future requests.
		close(release)
		synctest.Wait()
		require.Equal(t, models["gpt-5.5"], catalog.lookup(t.Context(), key, "gpt-5.5", time.Now(), nil))
	})
}

// P2-03：验证有界容量与空闲回收——回收跳过正在刷新的单飞条目并优先保留处于失败退避期内的条目。
func TestModelProtocolCatalogEvictsIdleAndRespectsCapacityCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		catalog := modelProtocolCatalog{maxEntries: 3}
		models := map[string][]string{"gpt-5.5": {APIProtocolResponses}}
		start := time.Now()

		// 1. 写入 3 条记录：k1 普通旧缓存，k2 失败退避，k3 正在刷新（单飞）。
		catalog.store("k1", models, nil, start)
		catalog.store("k2", nil, errors.New("upstream 401"), start.Add(time.Second))

		releaseK3 := make(chan struct{})
		var k3Refreshes atomic.Int32
		go func() {
			_ = catalog.lookup(t.Context(), "k3", "gpt-5.5", start.Add(2*time.Second), func() {
				k3Refreshes.Add(1)
				<-releaseK3
				catalog.store("k3", models, nil, time.Now())
			})
		}()
		synctest.Wait()

		// 2. 写入第 4 条 k4 触发容量上限：优先淘汰非退避、非刷新的最旧条目 k1，保留 k2（退避）与 k3（刷新中）。
		catalog.store("k4", models, nil, start.Add(3*time.Second))
		catalog.mu.Lock()
		require.NotContains(t, catalog.entries, "k1", "oldest idle non-backoff entry must be evicted")
		require.Contains(t, catalog.entries, "k2", "active failure backoff entry must be preserved over idle entry")
		require.Contains(t, catalog.entries, "k3", "in-flight refreshing entry must never be evicted")
		require.Contains(t, catalog.entries, "k4")
		catalog.mu.Unlock()

		// 3. k3 在刷新期间的后续调用仍共享单飞，不触发第二次刷新。
		time.Sleep(modelProtocolCatalogFirstLoadWait)
		require.Nil(t, catalog.lookup(t.Context(), "k3", "gpt-5.5", time.Now(), func() {
			k3Refreshes.Add(1)
		}))
		require.EqualValues(t, 1, k3Refreshes.Load())
		close(releaseK3)
		synctest.Wait()

		// 4. 超过空闲回收阈值（2h）后访问新键 k5，自动清理过期空闲条目 k4 与退避期已过的 k2。
		time.Sleep(modelProtocolCatalogIdleTTL + time.Minute)
		catalog.store("k5", models, nil, time.Now())
		catalog.mu.Lock()
		require.NotContains(t, catalog.entries, "k2")
		require.NotContains(t, catalog.entries, "k4")
		require.Contains(t, catalog.entries, "k5")
		catalog.mu.Unlock()
	})
}

// P2-R2-01：当全部容量槽位都处于 refreshing 状态无可淘汰时，拒绝新增无界条目并立即返回 nil，
// 严格守住 maxEntries 硬容量上限；待任一刷新完成后可恢复写入并维持上限。
func TestModelProtocolCatalogHardCapWhenAllEntriesRefreshing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		catalog := modelProtocolCatalog{maxEntries: 2}
		models := map[string][]string{"gpt-5.5": {APIProtocolResponses}}
		release1, release2 := make(chan struct{}), make(chan struct{})
		var k3Refreshes atomic.Int32

		go func() {
			_ = catalog.lookup(t.Context(), "k1", "gpt-5.5", time.Now(), func() {
				<-release1
				catalog.store("k1", models, nil, time.Now())
			})
		}()
		go func() {
			_ = catalog.lookup(t.Context(), "k2", "gpt-5.5", time.Now(), func() {
				<-release2
				catalog.store("k2", models, nil, time.Now())
			})
		}()
		synctest.Wait()

		// 两个槽位均在 refreshing 中：k3 必须被拒绝入表，直接回落 nil，不得触发刷新或突破上限。
		require.Nil(t, catalog.lookup(t.Context(), "k3", "gpt-5.5", time.Now(), func() {
			k3Refreshes.Add(1)
		}))
		require.Zero(t, k3Refreshes.Load(), "saturated refreshing cache must not spawn unbounded refresh")
		catalog.mu.Lock()
		require.Len(t, catalog.entries, 2, "entry count must never exceed maxEntries hard cap")
		require.Contains(t, catalog.entries, "k1")
		require.Contains(t, catalog.entries, "k2")
		require.NotContains(t, catalog.entries, "k3")
		catalog.mu.Unlock()

		// 直接 store 新键同样不得突破硬上限。
		catalog.store("k3", models, nil, time.Now())
		catalog.mu.Lock()
		require.Len(t, catalog.entries, 2)
		require.NotContains(t, catalog.entries, "k3")
		catalog.mu.Unlock()

		// 释放 k1 后 k1 变为可淘汰条目，k3 恢复可写且依然维持 len <= 2。
		close(release1)
		synctest.Wait()
		catalog.store("k3", models, nil, time.Now().Add(time.Second))
		catalog.mu.Lock()
		require.Len(t, catalog.entries, 2)
		require.Contains(t, catalog.entries, "k2", "still-refreshing k2 must remain protected")
		require.Contains(t, catalog.entries, "k3")
		catalog.mu.Unlock()

		close(release2)
		synctest.Wait()
	})
}

// 官方默认地址和自定义上游均按「账号身份 + 规范化 URL」隔离；请求头覆写正常生效。
func TestModelProtocolCatalogKeyAndHeaders(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	official := testCatalogAggregatorAccount(21)
	base := official.GetCNProtocolBaseURL(APIProtocolChatCompletions)
	modelsURL := buildOpenAIModelsURL(base)
	require.Equal(t, "https://catalog-aggregator.example/provider/v1/models", modelsURL)
	require.Equal(t, modelsURL+"#account=21", modelProtocolCatalogKey(official, modelsURL))
	require.Equal(t, modelsURL+"#account=22", modelProtocolCatalogKey(testCatalogAggregatorAccount(22), modelsURL))

	// 等价 URL（大写主机、默认端口 :443、尾斜杠）规范化为同一个键；不同路径或不同端口严格隔离。
	require.Equal(
		t,
		modelProtocolCatalogKey(official, "https://catalog-aggregator.example/provider/v1/models"),
		modelProtocolCatalogKey(official, " https://CATALOG-AGGREGATOR.EXAMPLE:443/provider/v1/models/ "),
	)
	require.NotEqual(
		t,
		modelProtocolCatalogKey(official, "https://catalog-aggregator.example/provider/v1/models"),
		modelProtocolCatalogKey(official, "https://catalog-aggregator.example:8443/provider/v1/models"),
	)
	require.NotEqual(
		t,
		modelProtocolCatalogKey(official, "https://catalog-aggregator.example/provider/v1/models"),
		modelProtocolCatalogKey(official, "https://other.example/provider/v1/models"),
	)

	headers := modelProtocolCatalogHeaders(official, modelsURL)
	require.Equal(t, "Bearer user_test_key", headers.Get("Authorization"))
	require.Equal(t, "application/json", headers.Get("Accept"))

	custom := testCatalogAggregatorAccount(23)
	custom.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://relay.example/v1"}
	custom.Credentials["header_override_enabled"] = true
	custom.Credentials["header_overrides"] = map[string]any{
		"X-Tenant":      "t-1",
		"Authorization": "blocked-override",
	}
	customBase := custom.GetCNProtocolBaseURL(APIProtocolChatCompletions)
	customURL := buildOpenAIModelsURL(customBase)
	require.Equal(t, customURL+"#account=23", modelProtocolCatalogKey(custom, customURL))
	headers = modelProtocolCatalogHeaders(custom, customURL)
	require.Equal(t, "t-1", getHeaderRaw(headers, "x-tenant"))
	require.Equal(t, "Bearer user_test_key", headers.Get("Authorization"), "blocked auth header override must not clobber bearer key")
}

// P2-04：未持久化账号（nil 或 ID <= 0）绝不共享 account=0 缓存键，不同凭据/头覆写各自隔离目录与退避。
func TestModelProtocolCatalogEphemeralAccountsIsolatedByCredentials(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	const modelsURL = "https://catalog-aggregator.example/provider/v1/models"
	nilKey := modelProtocolCatalogKey(nil, modelsURL)
	require.NotContains(t, nilKey, "#account=0")
	require.Contains(t, nilKey, "#ephemeral=")

	unsavedBad := testCatalogAggregatorAccount(0)
	unsavedBad.Credentials["api_key"] = "invalid-key"
	unsavedChat := testCatalogAggregatorAccount(0)
	unsavedChat.Credentials["api_key"] = "healthy-key-chat"
	unsavedResp := testCatalogAggregatorAccount(0)
	unsavedResp.Credentials["api_key"] = "healthy-key-chat"
	unsavedResp.Credentials["header_override_enabled"] = true
	unsavedResp.Credentials["header_overrides"] = map[string]any{"X-Tenant": "responses-tenant"}

	keyBad := modelProtocolCatalogKey(unsavedBad, modelsURL)
	keyChat := modelProtocolCatalogKey(unsavedChat, modelsURL)
	keyResp := modelProtocolCatalogKey(unsavedResp, modelsURL)
	require.NotContains(t, keyBad, "#account=0")
	require.NotEqual(t, keyBad, keyChat, "different api_keys on unsaved accounts must produce distinct keys")
	require.NotEqual(t, keyChat, keyResp, "different header_overrides on unsaved accounts must produce distinct keys")

	t.Cleanup(func() {
		upstreamModelProtocols.mu.Lock()
		defer upstreamModelProtocols.mu.Unlock()
		delete(upstreamModelProtocols.entries, keyBad)
		delete(upstreamModelProtocols.entries, keyChat)
		delete(upstreamModelProtocols.entries, keyResp)
	})

	upstream := &modelCatalogAccountUpstream{failureStatus: http.StatusUnauthorized}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	require.Nil(t, svc.modelCatalogProtocols(t.Context(), unsavedBad, "vendor/model"))
	require.Equal(t, []string{APIProtocolChatCompletions}, svc.modelCatalogProtocols(t.Context(), unsavedChat, "vendor/model"))
	require.Equal(t, []string{APIProtocolResponses}, svc.modelCatalogProtocols(t.Context(), unsavedResp, "vendor/model"))
}

// P2-02：并发在启用 header_overrides 的同一 *Account 上查询目录与构造请求头，-race 下零数据竞争。
func TestModelProtocolCatalogConcurrentHeaderOverridesNoRace(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	upstream := &testModelCatalogStaticUpstream{status: http.StatusOK, body: testModelProtocolCatalogSample}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	id := time.Now().UnixNano()
	shared := testCatalogAggregatorAccount(id)
	shared.Credentials["header_override_enabled"] = true
	shared.Credentials["header_overrides"] = map[string]any{
		"X-Tenant": "race-tenant",
		"X-Region": "cn-east",
	}
	modelsURL := buildOpenAIModelsURL(shared.GetCNProtocolBaseURL(APIProtocolChatCompletions))
	t.Cleanup(func() {
		upstreamModelProtocols.mu.Lock()
		defer upstreamModelProtocols.mu.Unlock()
		delete(upstreamModelProtocols.entries, modelProtocolCatalogKey(shared, modelsURL))
	})

	const workers = 16
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			hdrs := modelProtocolCatalogHeaders(shared, modelsURL)
			require.Equal(t, "race-tenant", getHeaderRaw(hdrs, "x-tenant"))
			require.Equal(t, "cn-east", getHeaderRaw(hdrs, "x-region"))
			protocols := svc.modelCatalogProtocols(t.Context(), shared, "deepseek/deepseek-v4-flash")
			require.Equal(t, []string{APIProtocolChatCompletions, APIProtocolResponses}, protocols)
		}()
	}
	wg.Wait()
}

type modelCatalogAccountUpstream struct {
	HTTPUpstream
	mu            sync.Mutex
	requests      []*http.Request
	failureStatus int
	failureErr    error
	failHosts     map[string]int
}

func (u *modelCatalogAccountUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.requests = append(u.requests, req)
	u.mu.Unlock()
	if status, failed := u.failHosts[req.URL.Hostname()]; failed {
		return newJSONResponse(status, `{"error":"upstream failed"}`), nil
	}
	if req.Header.Get("Authorization") == "Bearer invalid-key" {
		if u.failureErr != nil {
			return nil, u.failureErr
		}
		return newJSONResponse(u.failureStatus, `{"error":"invalid credentials"}`), nil
	}
	endpoint := "/chat/completions"
	if getHeaderRaw(req.Header, "x-tenant") == "responses-tenant" || req.URL.Hostname() == "responses-host.example" {
		endpoint = "/responses"
	}
	return newJSONResponse(http.StatusOK, fmt.Sprintf(`{"data":[{"id":"vendor/model","supported_endpoints":[%q]}]}`, endpoint)), nil
}

// V11-AC28：官方默认地址按账号隔离，单账号 401/403/传输失败仅触发该账号退避，
// 不影响同地址健康账号，且不同租户头各自缓存独立目录。
func TestModelProtocolCatalogOfficialAccountsAreIsolated(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	for _, tc := range []struct {
		name   string
		status int
		err    error
	}{
		{name: "unauthorized", status: http.StatusUnauthorized},
		{name: "forbidden", status: http.StatusForbidden},
		{name: "transport", err: errors.New("upstream connection failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &modelCatalogAccountUpstream{failureStatus: tc.status, failureErr: tc.err}
			svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			id := time.Now().UnixNano()
			bad, chat, responses := testCatalogAggregatorAccount(id), testCatalogAggregatorAccount(id+1), testCatalogAggregatorAccount(id+2)
			bad.Credentials["api_key"] = "invalid-key"
			responses.Credentials["header_override_enabled"] = true
			responses.Credentials["header_overrides"] = map[string]any{"X-Tenant": "responses-tenant"}
			modelsURL := buildOpenAIModelsURL(bad.GetCNProtocolBaseURL(APIProtocolChatCompletions))
			t.Cleanup(func() {
				upstreamModelProtocols.mu.Lock()
				defer upstreamModelProtocols.mu.Unlock()
				for _, account := range []*Account{bad, chat, responses} {
					delete(upstreamModelProtocols.entries, modelProtocolCatalogKey(account, modelsURL))
				}
			})

			require.Nil(t, svc.modelCatalogProtocols(t.Context(), bad, "vendor/model"))
			require.Equal(t, APIProtocolChatCompletions, svc.resolveUpstreamProtocolFor(t.Context(), chat, APIProtocolResponses, "vendor/model"), "a healthy account fetches its own catalog despite another account's backoff")
			require.Equal(t, APIProtocolResponses, svc.resolveUpstreamProtocolFor(t.Context(), responses, APIProtocolChatCompletions, "vendor/model"), "successful catalogs stay isolated when headers select different tenants")
			require.Equal(t, []string{APIProtocolChatCompletions}, svc.modelCatalogProtocols(t.Context(), chat, "vendor/model"))
			require.Nil(t, svc.modelCatalogProtocols(t.Context(), bad, "vendor/model"))
			upstream.mu.Lock()
			defer upstream.mu.Unlock()
			require.Len(t, upstream.requests, 3, "each healthy account fetches once; the failed account remains in its own backoff")
			for _, req := range upstream.requests {
				require.Equal(t, modelsURL, req.URL.String(), "all accounts use the same official model-list URL")
			}
		})
	}
}

// V11-AC28：两账号同协议不同 URL、以及同账号不同 URL 间缓存与失败退避完全隔离。
func TestModelProtocolCatalogSameAccountAndCrossAccountDifferentURLsIsolated(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	upstream := &modelCatalogAccountUpstream{
		failHosts: map[string]int{"failing-host.example": http.StatusServiceUnavailable},
	}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	id := time.Now().UnixNano()

	urlFail := "https://failing-host.example/v1/models"
	urlChat := "https://chat-host.example/v1/models"
	urlResp := "https://responses-host.example/v1/models"

	acctA := testCatalogAggregatorAccount(id)
	acctB := testCatalogAggregatorAccount(id + 1)
	t.Cleanup(func() {
		upstreamModelProtocols.mu.Lock()
		defer upstreamModelProtocols.mu.Unlock()
		for _, acct := range []*Account{acctA, acctB} {
			for _, u := range []string{urlFail, urlChat, urlResp} {
				delete(upstreamModelProtocols.entries, modelProtocolCatalogKey(acct, u))
			}
		}
	})

	// 1. 同账号 A 请求失败地址进入退避，但切换另一个健康地址立即成功（按账号+URL 隔离）。
	acctA.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://failing-host.example/v1"}
	require.Nil(t, svc.modelCatalogProtocols(t.Context(), acctA, "vendor/model"))
	acctA.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://responses-host.example/v1"}
	require.Equal(t, []string{APIProtocolResponses}, svc.modelCatalogProtocols(t.Context(), acctA, "vendor/model"))
	// 再切回失败地址仍在退避中，不额外触发请求。
	acctA.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://failing-host.example/v1"}
	require.Nil(t, svc.modelCatalogProtocols(t.Context(), acctA, "vendor/model"))

	// 2. 两账号同协议不同 URL（acctA 用 responses-host，acctB 用 chat-host）互不串味。
	acctA.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://responses-host.example/v1"}
	acctB.Credentials["api_base_urls"] = map[string]any{APIProtocolChatCompletions: "https://chat-host.example/v1"}
	require.Equal(t, []string{APIProtocolResponses}, svc.modelCatalogProtocols(t.Context(), acctA, "vendor/model"))
	require.Equal(t, []string{APIProtocolChatCompletions}, svc.modelCatalogProtocols(t.Context(), acctB, "vendor/model"))

	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Len(t, upstream.requests, 3, "failing-host once, responses-host once for acctA, chat-host once for acctB")
}

func TestModelProtocolSetUsesCatalog(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	account := testCatalogAggregatorAccount(11)
	both := []string{APIProtocolChatCompletions, APIProtocolResponses}

	// 目录声明两种协议：入站同协议直通；Anthropic 入站走首选（内置规则没有命中时为 Chat Completions）。
	require.Equal(t, APIProtocolResponses, resolveUpstreamProtocol(account, APIProtocolResponses, "deepseek/deepseek-v4-flash", both))
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, APIProtocolChatCompletions, "deepseek/deepseek-v4-flash", both))
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, APIProtocolAnthropic, "deepseek/deepseek-v4-flash", both))
	// GPT 的首选沿用内置规则（Responses）。
	require.Equal(t, APIProtocolResponses, resolveUpstreamProtocol(account, APIProtocolAnthropic, "gpt-5.5", both))
	// 目录只声明 Chat Completions：Responses 入站也转换到 Chat Completions。
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, APIProtocolResponses, "deepseek/deepseek-v4-flash-fast", []string{APIProtocolChatCompletions}))
	require.Equal(t, APIProtocolAnthropic, resolveUpstreamProtocol(account, APIProtocolResponses, "claude-sonnet-4-6", []string{APIProtocolAnthropic}))

	// 账号规则命中时优先于目录；已配置但未命中时仍使用目录。
	account.Credentials["protocol_rules"] = []any{map[string]any{"pattern": "deepseek/*", "protocol": APIProtocolChatCompletions}}
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, APIProtocolResponses, "deepseek/deepseek-v4-flash", both))
	require.Equal(t, APIProtocolResponses, resolveUpstreamProtocol(account, APIProtocolResponses, "zai-org/glm-5.3", both))

	// 显式协议优先于一切。
	account.Credentials["api_protocol"] = APIProtocolChatCompletions
	require.Equal(t, APIProtocolChatCompletions, resolveUpstreamProtocol(account, APIProtocolResponses, "zai-org/glm-5.3", both))
}

func TestProtocolRulesWithProtocolSets(t *testing.T) {
	credentials := map[string]any{"protocol_rules": []any{
		map[string]any{"pattern": " GPT-* ", "protocol": APIProtocolResponses, "protocols": []any{APIProtocolChatCompletions, APIProtocolResponses, APIProtocolChatCompletions}},
		map[string]any{"pattern": "qwen*", "protocols": []any{APIProtocolAnthropic}},
		map[string]any{"pattern": "glm-*", "protocol": APIProtocolChatCompletions},
	}}
	require.NoError(t, NormalizeProtocolRulesCredentials(credentials))
	require.Equal(t, []any{
		map[string]any{"pattern": "gpt-*", "protocol": APIProtocolResponses, "protocols": []any{APIProtocolResponses, APIProtocolChatCompletions}},
		map[string]any{"pattern": "qwen*", "protocol": APIProtocolAnthropic},
		map[string]any{"pattern": "glm-*", "protocol": APIProtocolChatCompletions},
	}, credentials["protocol_rules"])

	badCases := []map[string]any{
		{"protocol_rules": []any{map[string]any{"pattern": "gpt-*", "protocols": []any{"responses", "bogus"}}}},
		{"protocol_rules": []any{map[string]any{"pattern": "gpt*foo", "protocol": APIProtocolResponses}}},
		{"protocol_rules": []any{map[string]any{"pattern": "gpt 5", "protocol": APIProtocolResponses}}},
		{"protocol_rules": "not-an-array"},
	}
	for _, bad := range badCases {
		require.Error(t, NormalizeProtocolRulesCredentials(bad))
	}
}

type testModelCatalogStaticUpstream struct {
	HTTPUpstream
	mu       sync.Mutex
	requests []*http.Request
	status   int
	body     string
}

func (u *testModelCatalogStaticUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	u.mu.Lock()
	u.requests = append(u.requests, req)
	u.mu.Unlock()
	return newJSONResponse(u.status, u.body), nil
}

// 目录缺失时网关拉取目录，首个请求即按目录分流；自定义上游按账号各自拉取并带上账号请求头覆写。
func TestGatewayFetchesModelCatalogPerAccount(t *testing.T) {
	registerTestCatalogAggregatorProfile(t)

	base := fmt.Sprintf("http://catalog-fetch-%d.example/provider/v1", time.Now().UnixNano())
	newAccount := func(id int64) *Account {
		account := testCatalogAggregatorAccount(id)
		account.Credentials["api_base_urls"] = map[string]any{
			APIProtocolChatCompletions: base,
			APIProtocolResponses:       base,
			APIProtocolAnthropic:       strings.TrimSuffix(base, "/v1"),
		}
		account.Credentials["header_override_enabled"] = true
		account.Credentials["header_overrides"] = map[string]any{"X-Tenant": fmt.Sprintf("t-%d", id)}
		return account
	}
	upstream := &testModelCatalogStaticUpstream{status: http.StatusOK, body: testModelProtocolCatalogSample}
	svc := &OpenAIGatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	both := []string{APIProtocolChatCompletions, APIProtocolResponses}

	first, second := newAccount(13), newAccount(14)
	modelsURL := buildOpenAIModelsURL(base)
	t.Cleanup(func() {
		upstreamModelProtocols.mu.Lock()
		defer upstreamModelProtocols.mu.Unlock()
		delete(upstreamModelProtocols.entries, modelProtocolCatalogKey(first, modelsURL))
		delete(upstreamModelProtocols.entries, modelProtocolCatalogKey(second, modelsURL))
	})

	require.Equal(t, both, svc.modelCatalogProtocols(t.Context(), first, "deepseek/deepseek-v4-flash"))
	require.Equal(t, both, svc.modelCatalogProtocols(t.Context(), first, "deepseek/deepseek-v4-flash"))
	require.Equal(t, both, svc.modelCatalogProtocols(t.Context(), second, "deepseek/deepseek-v4-flash"))

	upstream.mu.Lock()
	defer upstream.mu.Unlock()
	require.Len(t, upstream.requests, 2, "one fetch per account on a custom upstream")
	for i, account := range []*Account{first, second} {
		req := upstream.requests[i]
		require.Equal(t, "/provider/v1/models", req.URL.Path)
		require.Equal(t, "Bearer user_test_key", req.Header.Get("Authorization"))
		require.Equal(t, fmt.Sprintf("t-%d", account.ID), getHeaderRaw(req.Header, "x-tenant"))
	}
}
