//go:build unit

package service

// T16 逐例对照（只读来源：上游 45b51a8ac 的
// backend/internal/service/grok_model_catalog_sync_test.go）。
//
// 这里只固定本地实现同层且此前没有被精确断言的契约：
//   - 手工同步在 HTTP / 响应体失败时保留上一次成功快照（源 #3、#5）
//   - 观察写入失败返回 internal（源 #6）
//   - 404/405 configured fallback 不刷新成功快照（源 #2）
//   - 手工同步忽略 TTL（源 #10）
//   - 观察时间跨 CAS 重试保持稳定（源 #12）
//   - API key / 自定义 URL 的身份写入 scope（源 #13）
//   - 非 Grok 不带 discovery_source（源 #9）
//   - 后台在缺失 scope / scope 变化 / 未来时间戳时仍抓取（源 #15）
//   - 后台失败保留成功快照（源 #17）
//   - 后台使用账号代理（源 #18）
//   - 后台迟到结果不覆盖更新的成功（源 #19）
//
// 源 #1、#7 依赖上游 models.dev metadata registry，本地实现没有该层，
// 因此不做等价用例；#4 的“写失败仍保留 HTTP 分类”由本地 Persist 的
// 失败不入库语义覆盖但不再重复构造；#8、#14 已有本地用例覆盖。
//
// 全部用例使用合成 HTTP 夹具，不访问真实 provider 或网络。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

func t16CatalogExtra(t *testing.T, models []string, fetchedAt time.Time, scope *GrokCatalogScope) map[string]any {
	t.Helper()
	started := fetchedAt.Add(-time.Second).UTC().Format(time.RFC3339Nano)
	finished := fetchedAt.UTC().Format(time.RFC3339Nano)
	snapshot := &GrokObservedModelsSnapshot{
		Models:           models,
		FetchedAt:        finished,
		Source:           "upstream_v1_models",
		Scope:            scope,
		SuccessStartedAt: started,
		LastAttempt: &GrokCatalogAttempt{
			StartedAt: started, FinishedAt: finished, Status: grokCatalogStatusSuccess, Scope: scope,
		},
	}
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	var decoded any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return map[string]any{grokObservedModelsExtraKey: decoded}
}

func t16StoredCatalogSnapshot(t *testing.T, repo *grokCatalogMemoryRepo, accountID int64) *GrokObservedModelsSnapshot {
	t.Helper()
	stored, err := repo.GetByID(context.Background(), accountID)
	require.NoError(t, err)
	snapshot := parseGrokObservedModels(stored.Extra)
	require.NotNil(t, snapshot)
	return snapshot
}

func t16SyncError(t *testing.T, err error) *UpstreamModelSyncError {
	t.Helper()
	require.Error(t, err)
	var syncErr *UpstreamModelSyncError
	require.ErrorAs(t, err, &syncErr)
	return syncErr
}

func t16CatalogOAuthAccountWithSuccess(t *testing.T, models []string, fetchedAt time.Time) *Account {
	t.Helper()
	const base = "https://cli-chat-proxy.grok.com/v1"
	account := grokOAuthModelSyncTestAccount(base)
	scope, err := NewGrokCatalogScope(account.ID, account.Type, base+"/models")
	require.NoError(t, err)
	account.Extra = t16CatalogExtra(t, models, fetchedAt.UTC(), scope)
	return account
}

// 上游 TestGrokCatalogSyncKeepsSuccessOnHTTPErrors。
func TestGrokT16ParityManualSyncKeepsSuccessOnHTTPErrors(t *testing.T) {
	for _, status := range []int{
		http.StatusUnauthorized,
		http.StatusForbidden,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			account := t16CatalogOAuthAccountWithSuccess(t, []string{"grok-4.7"}, time.Now().Add(-time.Hour))
			previous := parseGrokObservedModels(account.Extra)
			require.NotNil(t, previous)
			repo := newGrokCatalogMemoryRepo(account)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader(`{"error":"hidden-upstream-body"}`)),
			}}
			svc := &AccountTestService{
				cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
				grokTokenProvider: NewGrokTokenProvider(repo, nil),
			}

			catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
			require.Nil(t, catalog)
			syncErr := t16SyncError(t, err)
			require.Equal(t, status, syncErr.StatusCode)

			snapshot := t16StoredCatalogSnapshot(t, repo, account.ID)
			require.Equal(t, previous.Models, snapshot.Models)
			require.Equal(t, previous.FetchedAt, snapshot.FetchedAt)
			require.Equal(t, previous.SuccessStartedAt, snapshot.SuccessStartedAt)
			require.Equal(t, grokCatalogStatusFailed, snapshot.LastAttempt.Status)
			require.Equal(t, "http_error", snapshot.LastAttempt.ErrorCode)
			require.NotContains(t, fmt.Sprintf("%+v", snapshot), "hidden-upstream-body")
			require.NotContains(t, err.Error(), "hidden-upstream-body")
		})
	}
}

// 上游 TestGrokCatalogSyncHTTPErrorSurvivesObservationSaveFailure：抓取失败时
// 观察写入也失败，返回的仍是 HTTP 分类，且不暴露存储错误文本。
func TestGrokT16ParityManualSyncHTTPErrorSurvivesSaveFailure(t *testing.T) {
	account := t16CatalogOAuthAccountWithSuccess(t, []string{"grok-4.7"}, time.Now().Add(-time.Hour))
	previous := parseGrokObservedModels(account.Extra)
	inner := newGrokCatalogMemoryRepo(account)
	repo := t16CatalogCASFailureRepo{grokCatalogMemoryRepo: inner, err: errors.New("database unavailable")}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusForbidden,
		Body:       io.NopCloser(strings.NewReader(`{"error":"hidden-upstream-body"}`)),
	}}
	svc := &AccountTestService{
		cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
		grokTokenProvider: NewGrokTokenProvider(inner, nil),
	}

	_, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
	syncErr := t16SyncError(t, err)
	require.Equal(t, http.StatusForbidden, syncErr.StatusCode)
	require.NotContains(t, err.Error(), "database unavailable")
	require.NotContains(t, err.Error(), "Failed to save upstream model catalog")

	snapshot := t16StoredCatalogSnapshot(t, inner, account.ID)
	require.Equal(t, previous.Models, snapshot.Models)
	require.Equal(t, previous.FetchedAt, snapshot.FetchedAt)
}

// 上游 TestGrokCatalogSyncKeepsSuccessOnEmptyMalformedAndOversize。
func TestGrokT16ParityManualSyncKeepsSuccessOnBodyFailures(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		limit   int64
		message string
		code    string
	}{
		{
			name:    "empty",
			body:    `{"data":[]}`,
			message: "Upstream returned no supported models",
			code:    "empty_catalog",
		},
		{
			name:    "malformed",
			body:    `not-json`,
			message: "Upstream model list response was not valid JSON",
			code:    "invalid_response",
		},
		{
			name:    "error envelope",
			body:    `{"error":{"message":"hidden-upstream-body"}}`,
			message: "Upstream model list response was not valid JSON",
			code:    "invalid_response",
		},
		{
			name:    "too large",
			body:    `{"data":[{"model":"grok-overflow"}]}` + strings.Repeat(" ", 80),
			limit:   int64(len(`{"data":[{"model":"grok-overflow"}]}`)),
			message: "Upstream model list response is too large",
			code:    "too_large",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := t16CatalogOAuthAccountWithSuccess(t, []string{"grok-4.7"}, time.Now().Add(-time.Hour))
			previous := parseGrokObservedModels(account.Extra)
			repo := newGrokCatalogMemoryRepo(account)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(tt.body)),
			}}
			cfg := upstreamModelSyncTestConfig()
			if tt.limit > 0 {
				cfg.Gateway.ModelsListReadMaxBytes = tt.limit
			}
			svc := &AccountTestService{
				cfg: cfg, httpUpstream: upstream, accountRepo: repo,
				grokTokenProvider: NewGrokTokenProvider(repo, nil),
			}

			_, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
			require.Equal(t, tt.message, err.Error())
			require.Equal(t, UpstreamModelSyncErrorUpstream, t16SyncError(t, err).Kind)

			snapshot := t16StoredCatalogSnapshot(t, repo, account.ID)
			require.Equal(t, previous.Models, snapshot.Models)
			require.Equal(t, previous.FetchedAt, snapshot.FetchedAt)
			require.Equal(t, grokCatalogStatusFailed, snapshot.LastAttempt.Status)
			require.Equal(t, tt.code, snapshot.LastAttempt.ErrorCode)
			require.NotContains(t, snapshot.Models, "grok-overflow")
			require.NotContains(t, fmt.Sprintf("%+v", snapshot), "hidden-upstream-body")
		})
	}
}

type t16CatalogCASFailureRepo struct {
	*grokCatalogMemoryRepo
	err error
}

func (r t16CatalogCASFailureRepo) CompareAndSwapGrokObservedModels(context.Context, int64, json.RawMessage, json.RawMessage) (bool, error) {
	return false, r.err
}

// 上游 TestGrokCatalogSyncReportsCatalogSaveFailureAsInternal。
func TestGrokT16ParityManualSyncSaveFailureIsInternal(t *testing.T) {
	account := t16CatalogOAuthAccountWithSuccess(t, []string{"grok-old"}, time.Now().Add(-time.Hour))
	repo := t16CatalogCASFailureRepo{
		grokCatalogMemoryRepo: newGrokCatalogMemoryRepo(account),
		err:                   errors.New("database unavailable"),
	}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"model":"grok-4.7"}]}`)),
	}}
	svc := &AccountTestService{
		cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
		grokTokenProvider: NewGrokTokenProvider(repo.grokCatalogMemoryRepo, nil),
	}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
	require.Nil(t, catalog)
	syncErr := t16SyncError(t, err)
	require.Equal(t, UpstreamModelSyncErrorInternal, syncErr.Kind)
	require.Equal(t, "Failed to save upstream model catalog", err.Error())
	require.NotContains(t, err.Error(), "database unavailable")
	require.Equal(t, []string{"grok-old"}, t16StoredCatalogSnapshot(t, repo.grokCatalogMemoryRepo, account.ID).Models)
}

// 上游 TestGrokCatalogSyncConfiguredFallbackDoesNotRefreshSuccess。
func TestGrokT16ParityManualSyncConfiguredFallbackKeepsSuccess(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			account := t16CatalogOAuthAccountWithSuccess(t, []string{"grok-4.7"}, time.Now().Add(-time.Hour))
			account.Credentials["model_mapping"] = map[string]any{
				"alias":    "grok-configured",
				"wildcard": "grok-*",
			}
			previous := parseGrokObservedModels(account.Extra)
			repo := newGrokCatalogMemoryRepo(account)
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader(`{"error":"hidden-upstream-body"}`)),
			}}
			svc := &AccountTestService{
				cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
				grokTokenProvider: NewGrokTokenProvider(repo, nil),
			}

			catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
			require.NoError(t, err)
			require.Equal(t, "configured_fallback", catalog.DiscoverySource)
			require.Equal(t, []string{"grok-configured"}, catalog.Models)
			require.Contains(t, catalog.Warnings, UpstreamModelSyncWarning{
				Code:    "grok_model_catalog_configured_fallback",
				Message: "Upstream model listing is unavailable; these are configured model IDs, not an upstream observation.",
			})

			snapshot := t16StoredCatalogSnapshot(t, repo, account.ID)
			require.Equal(t, previous.Models, snapshot.Models)
			require.Equal(t, previous.FetchedAt, snapshot.FetchedAt)
			require.Equal(t, previous.SuccessStartedAt, snapshot.SuccessStartedAt)
			require.Equal(t, previous.Scope.Fingerprint, snapshot.Scope.Fingerprint)
			require.Equal(t, grokCatalogStatusConfiguredFallback, snapshot.LastAttempt.Status)
			require.Equal(t, "http_error", snapshot.LastAttempt.ErrorCode)
			require.NotContains(t, fmt.Sprintf("%+v", snapshot), "hidden-upstream-body")
			require.NotContains(t, snapshot.Models, "grok-configured")
		})
	}
}

// 上游 TestGrokCatalogSyncConfigErrors 的分类断言。本地与上游有一处刻意差异：
// 凭据刷新失败被归为 upstream/transport（凭证端点也是上游），只有“没有可用的
// token 提供方/凭据”才是 configuration。两种情况都不派发请求并保留上次成功。
func TestGrokT16ParityManualSyncConfigErrorClassification(t *testing.T) {
	newFixture := func(t *testing.T) (*grokCatalogMemoryRepo, *httpUpstreamRecorder, *GrokObservedModelsSnapshot) {
		t.Helper()
		account := t16CatalogOAuthAccountWithSuccess(t, []string{"grok-4.7"}, time.Now().Add(-time.Hour))
		repo := newGrokCatalogMemoryRepo(account)
		return repo, &httpUpstreamRecorder{}, parseGrokObservedModels(account.Extra)
	}
	assertRetained := func(t *testing.T, repo *grokCatalogMemoryRepo, previous *GrokObservedModelsSnapshot, code string) {
		t.Helper()
		snapshot := t16StoredCatalogSnapshot(t, repo, previousAccountID(repo))
		require.Equal(t, previous.Models, snapshot.Models)
		require.Equal(t, previous.FetchedAt, snapshot.FetchedAt)
		require.NotNil(t, snapshot.LastAttempt)
		require.Equal(t, grokCatalogStatusFailed, snapshot.LastAttempt.Status)
		require.Equal(t, code, snapshot.LastAttempt.ErrorCode)
	}

	t.Run("missing token provider is configuration", func(t *testing.T) {
		repo, upstream, previous := newFixture(t)
		svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo}
		account, err := repo.GetByID(context.Background(), previousAccountID(repo))
		require.NoError(t, err)

		_, err = svc.SyncUpstreamModelCatalog(context.Background(), account)
		require.Equal(t, "Grok token provider is not configured", err.Error())
		require.Equal(t, UpstreamModelSyncErrorConfiguration, t16SyncError(t, err).Kind)
		require.Empty(t, upstream.requests)
		assertRetained(t, repo, previous, "configuration")
		require.Nil(t, t16StoredCatalogSnapshot(t, repo, previousAccountID(repo)).LastAttempt.Scope)
	})

	t.Run("credential refresh failure is upstream transport", func(t *testing.T) {
		repo, upstream, previous := newFixture(t)
		svc := &AccountTestService{
			cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
			grokTokenProvider: NewGrokTokenProvider(nil, nil),
		}
		repo.mu.Lock()
		repo.account.Credentials["expires_at"] = time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		repo.mu.Unlock()
		account, err := repo.GetByID(context.Background(), previousAccountID(repo))
		require.NoError(t, err)

		_, err = svc.SyncUpstreamModelCatalog(context.Background(), account)
		require.Equal(t, "Failed to get Grok access token", err.Error())
		require.Equal(t, UpstreamModelSyncErrorUpstream, t16SyncError(t, err).Kind)
		require.Empty(t, upstream.requests)
		assertRetained(t, repo, previous, "transport")
	})
}

func previousAccountID(repo *grokCatalogMemoryRepo) int64 {
	repo.mu.Lock()
	defer repo.mu.Unlock()
	return repo.account.ID
}

// 上游 TestGrokCatalogBackgroundNoTokenOrRejectedURL 的拒绝子例。本地在构造请求
// 之前就判定目标不可用，直接返回 invalid_destination：既不发请求也不写观察。
func TestGrokT16ParityBackgroundRejectsInsecureDestination(t *testing.T) {
	const accountID = 7604
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, accountID)
	cfg := &config.Config{}
	cfg.Security.URLAllowlist.Enabled = false
	cfg.Security.URLAllowlist.AllowInsecureHTTP = false
	svc.cfg = cfg
	account, err := repo.GetByID(context.Background(), accountID)
	require.NoError(t, err)
	scope, err := NewGrokCatalogScope(account.ID, account.Type, "https://cli-chat-proxy.grok.com/v1/models")
	require.NoError(t, err)
	previous := t16CatalogExtra(t, []string{"grok-4.7"}, time.Now().Add(-time.Hour), scope)
	repo.mu.Lock()
	repo.account.Credentials["base_url"] = "http://catalog-insecure.invalid/v1"
	repo.account.Extra = previous
	repo.mu.Unlock()
	account, err = repo.GetByID(context.Background(), accountID)
	require.NoError(t, err)

	require.Equal(t, "invalid_destination", svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Zero(t, upstream.modelsCount())
	require.Zero(t, grokCatalogCASCount(repo))
	stored := t16StoredCatalogSnapshot(t, repo, accountID)
	require.Equal(t, []string{"grok-4.7"}, stored.Models)
}

// 上游 TestGrokCatalogSyncManualIgnoresFreshTTL。
func TestGrokT16ParityManualSyncIgnoresFreshTTL(t *testing.T) {
	account := t16CatalogOAuthAccountWithSuccess(t, []string{"grok-old"}, time.Now().Add(-time.Minute))
	repo := newGrokCatalogMemoryRepo(account)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"model":"grok-4.7"}]}`)),
	}}
	svc := &AccountTestService{
		cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
	}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, []string{"grok-4.7"}, catalog.Models)
	require.Equal(t, []string{"grok-4.7"}, t16StoredCatalogSnapshot(t, repo, account.ID).Models)
	require.Len(t, upstream.requests, 1, "manual sync must not reuse a fresh snapshot")
}

type t16CatalogCASRecordRepo struct {
	*grokCatalogMemoryRepo
	mu       sync.Mutex
	payloads [][]byte
}

func (r *t16CatalogCASRecordRepo) CompareAndSwapGrokObservedModels(ctx context.Context, id int64, expected, next json.RawMessage) (bool, error) {
	r.mu.Lock()
	r.payloads = append(r.payloads, append([]byte(nil), next...))
	r.mu.Unlock()
	return r.grokCatalogMemoryRepo.CompareAndSwapGrokObservedModels(ctx, id, expected, next)
}

func (r *t16CatalogCASRecordRepo) recordedPayloads() [][]byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([][]byte, len(r.payloads))
	copy(out, r.payloads)
	return out
}

// 上游 TestGrokCatalogSyncObservationTimeIsStableAcrossCASRetry。
func TestGrokT16ParityManualSyncObservationTimeStableAcrossCASRetry(t *testing.T) {
	account := grokOAuthModelSyncTestAccount("https://cli-chat-proxy.grok.com/v1")
	inner := newGrokCatalogMemoryRepo(account)
	inner.conflictsRemaining = 1
	repo := &t16CatalogCASRecordRepo{grokCatalogMemoryRepo: inner}
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"model":"grok-4.7"}]}`)),
	}}
	svc := &AccountTestService{
		cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
		grokTokenProvider: NewGrokTokenProvider(inner, nil),
	}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
	require.NoError(t, err)
	require.NotNil(t, catalog)
	payloads := repo.recordedPayloads()
	require.GreaterOrEqual(t, len(payloads), 2)

	times := func(payload []byte) (started, finished string) {
		var attempt struct {
			LastAttempt struct {
				StartedAt  string `json:"started_at"`
				FinishedAt string `json:"finished_at"`
			} `json:"last_attempt"`
		}
		require.NoError(t, json.Unmarshal(payload, &attempt))
		return attempt.LastAttempt.StartedAt, attempt.LastAttempt.FinishedAt
	}
	firstStarted, firstFinished := times(payloads[0])
	secondStarted, secondFinished := times(payloads[1])
	require.NotEmpty(t, firstStarted)
	require.Equal(t, firstStarted, secondStarted, "CAS retry must reuse the attempt's observation time")
	require.Equal(t, firstFinished, secondFinished)
	require.Equal(t, grokCatalogStatusSuccess, t16StoredCatalogSnapshot(t, inner, account.ID).LastAttempt.Status)
}

// 上游 TestGrokCatalogSyncKeepsAPIKeyAndCustomURLIdentity / api key 子例。
func TestGrokT16ParityManualSyncAPIKeyKeepsItsOwnIdentity(t *testing.T) {
	account := &Account{
		ID:       21,
		Platform: PlatformGrok,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "xai-key",
			"base_url": "https://xai.example.com/v1",
		},
	}
	repo := newGrokCatalogMemoryRepo(account)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"model":"grok-4.7"}]}`)),
	}}
	svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "upstream", catalog.DiscoverySource)
	require.Len(t, upstream.requests, 1)
	req := upstream.requests[0]
	require.Equal(t, "https://xai.example.com/v1/models", req.URL.String())
	require.Equal(t, "Bearer xai-key", req.Header.Get("Authorization"))
	require.Empty(t, req.Header.Get("X-Grok-Client-Version"))
	require.Empty(t, req.Header.Get("X-UserID"))

	snapshot := t16StoredCatalogSnapshot(t, repo, account.ID)
	require.Equal(t, "https://xai.example.com/v1/models", snapshot.Scope.Endpoint)
	require.Equal(t, AccountTypeAPIKey, snapshot.Scope.AccountType)
}

// 上游 TestGrokCatalogSyncNonGrokOmitsDiscoverySource。
func TestGrokT16ParityManualSyncNonGrokOmitsDiscoverySource(t *testing.T) {
	account := &Account{
		ID:       44,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":  "key",
			"base_url": "https://provider.example/v1",
		},
	}
	repo := newGrokCatalogMemoryRepo(account)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"gpt-test"}]}`)),
	}}
	svc := &AccountTestService{cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo}

	catalog, err := svc.SyncUpstreamModelCatalog(context.Background(), account)
	require.NoError(t, err)
	require.Empty(t, catalog.DiscoverySource)
	raw, err := json.Marshal(catalog)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "discovery_source")
	require.Zero(t, repo.casCalls)
	require.Zero(t, repo.updateExtraCalls)
}

// 上游 TestGrokCatalogBackgroundFetchesWhenSnapshotCannotBeReused。
func TestGrokT16ParityBackgroundFetchesWhenSnapshotCannotBeReused(t *testing.T) {
	const accountID = 7601
	officialScope := func(account *Account) *GrokCatalogScope {
		t.Helper()
		scope, err := NewGrokCatalogScope(account.ID, account.Type, "https://cli-chat-proxy.grok.com/v1/models")
		require.NoError(t, err)
		return scope
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, repo *grokCatalogMemoryRepo)
	}{
		{
			name: "missing scope",
			setup: func(t *testing.T, repo *grokCatalogMemoryRepo) {
				t.Helper()
				repo.mu.Lock()
				defer repo.mu.Unlock()
				repo.account.Extra = t16CatalogExtra(t, []string{"grok-old"}, time.Now().Add(-time.Minute), nil)
			},
		},
		{
			name: "source changed",
			setup: func(t *testing.T, repo *grokCatalogMemoryRepo) {
				t.Helper()
				other, err := NewGrokCatalogScope(accountID, AccountTypeOAuth, "https://old.example.test/v1/models")
				require.NoError(t, err)
				repo.mu.Lock()
				defer repo.mu.Unlock()
				repo.account.Extra = t16CatalogExtra(t, []string{"grok-old"}, time.Now().Add(-time.Minute), other)
			},
		},
		{
			name: "future timestamp",
			setup: func(t *testing.T, repo *grokCatalogMemoryRepo) {
				t.Helper()
				account, err := repo.GetByID(context.Background(), accountID)
				require.NoError(t, err)
				extra := t16CatalogExtra(t, []string{"grok-old"}, time.Now().Add(-time.Hour), officialScope(account))
				observed := extra[grokObservedModelsExtraKey].(map[string]any)
				observed["fetched_at"] = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)
				repo.mu.Lock()
				defer repo.mu.Unlock()
				repo.account.Extra = extra
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo, upstream, svc := newGrokCatalogRefreshFixture(t, accountID)
			tt.setup(t, repo)
			account, err := repo.GetByID(context.Background(), accountID)
			require.NoError(t, err)

			require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
			require.Equal(t, 1, upstream.modelsCount())
			require.Equal(t, 1, grokCatalogCASCount(repo))
			require.Zero(t, repo.updateExtraCalls)
			snapshot := t16StoredCatalogSnapshot(t, repo, accountID)
			require.Equal(t, []string{"grok-4"}, snapshot.Models)
			require.Equal(t, "https://cli-chat-proxy.grok.com/v1/models", snapshot.Scope.Endpoint)
			require.Equal(t, grokCatalogStatusSuccess, snapshot.LastAttempt.Status)
		})
	}
}

// 上游 TestGrokCatalogBackgroundKeepsSuccessOnHTTPAndBodyFailures。
func TestGrokT16ParityBackgroundKeepsSuccessOnHTTPAndBodyFailures(t *testing.T) {
	const accountID = 7602
	staleFetchedAt := time.Now().Add(-(grokObservedModelsTTL + time.Hour))

	newFixture := func(t *testing.T) (*grokCatalogMemoryRepo, *grokCatalogModelsUpstream, *GrokQuotaService, *GrokObservedModelsSnapshot) {
		t.Helper()
		repo, upstream, svc := newGrokCatalogRefreshFixture(t, accountID)
		account, err := repo.GetByID(context.Background(), accountID)
		require.NoError(t, err)
		scope, err := NewGrokCatalogScope(account.ID, account.Type, "https://cli-chat-proxy.grok.com/v1/models")
		require.NoError(t, err)
		repo.mu.Lock()
		repo.account.Extra = t16CatalogExtra(t, []string{"grok-4.7"}, staleFetchedAt, scope)
		repo.mu.Unlock()
		account, err = repo.GetByID(context.Background(), accountID)
		require.NoError(t, err)
		return repo, upstream, svc, parseGrokObservedModels(account.Extra)
	}

	t.Run("http", func(t *testing.T) {
		for _, status := range []int{http.StatusForbidden, http.StatusTooManyRequests, http.StatusInternalServerError} {
			t.Run(http.StatusText(status), func(t *testing.T) {
				repo, upstream, svc, previous := newFixture(t)
				upstream.modelsStatus = status

				require.Equal(t, grokCatalogStatusFailed, svc.refreshGrokCatalog(context.Background(), grokCatalogRefreshAccount(t, repo, accountID), "access-token", ""))
				require.Equal(t, 1, upstream.modelsCount())
				snapshot := t16StoredCatalogSnapshot(t, repo, accountID)
				require.Equal(t, previous.Models, snapshot.Models)
				require.Equal(t, previous.FetchedAt, snapshot.FetchedAt)
				require.Equal(t, grokCatalogStatusFailed, snapshot.LastAttempt.Status)
				require.Equal(t, "http_error", snapshot.LastAttempt.ErrorCode)
			})
		}
	})

	t.Run("body", func(t *testing.T) {
		tests := []struct {
			name    string
			body    string
			limit   int64
			message string
			code    string
		}{
			{name: "empty", body: `{"data":[]}`, message: "Upstream returned no supported models", code: "empty_catalog"},
			{name: "malformed", body: `not-json`, message: "Upstream model list response was not valid JSON", code: "invalid_response"},
			{
				name:    "too large",
				body:    `{"data":[{"model":"grok-overflow"}]}` + strings.Repeat(" ", 80),
				limit:   int64(len(`{"data":[{"model":"grok-overflow"}]}`)),
				message: "Upstream model list response is too large",
				code:    "too_large",
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				repo, upstream, svc, previous := newFixture(t)
				cfg := upstreamModelSyncTestConfig()
				if tt.limit > 0 {
					cfg.Gateway.ModelsListReadMaxBytes = tt.limit
				}
				svc.cfg = cfg
				upstream.modelsBody = tt.body

				require.Equal(t, grokCatalogStatusFailed, svc.refreshGrokCatalog(context.Background(), grokCatalogRefreshAccount(t, repo, accountID), "access-token", ""))
				require.Equal(t, 1, upstream.modelsCount())
				snapshot := t16StoredCatalogSnapshot(t, repo, accountID)
				require.Equal(t, previous.Models, snapshot.Models)
				require.Equal(t, tt.code, snapshot.LastAttempt.ErrorCode)
				require.NotContains(t, snapshot.Models, "grok-overflow")
			})
		}
	})
}

type t16CatalogProxyUpstream struct {
	*grokHybridUpstream
	mu      sync.Mutex
	calls   int
	proxies []string
}

func (u *t16CatalogProxyUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	return u.respond(req, proxyURL, accountID, concurrency)
}

func (u *t16CatalogProxyUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(req, proxyURL, accountID, concurrency)
}

func (u *t16CatalogProxyUpstream) respond(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Path, "/models") {
		return u.grokHybridUpstream.Do(req, proxyURL, accountID, concurrency)
	}
	u.mu.Lock()
	u.calls++
	u.proxies = append(u.proxies, proxyURL)
	u.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(`{"data":[{"model":"grok-4"}]}`)),
	}, nil
}

func (u *t16CatalogProxyUpstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.calls
}

// 上游 TestGrokCatalogBackgroundUsesAccountProxy。本地后台刷新由调用方把
// 账号代理 URL 传入 refreshGrokCatalog，这里同时校验账号自身的 Proxy 解析。
func TestGrokT16ParityBackgroundUsesAccountProxy(t *testing.T) {
	account := healthyGrokQuotaOAuthAccount(7603)
	proxyID := int64(8)
	account.ProxyID = &proxyID
	account.Proxy = &Proxy{ID: proxyID, Protocol: "http", Host: "proxy.example.test", Port: 9090}
	repo := newGrokCatalogMemoryRepo(account)
	upstream := &t16CatalogProxyUpstream{grokHybridUpstream: &grokHybridUpstream{}}
	svc := &GrokQuotaService{accountRepo: repo, httpUpstream: upstream, tokenProvider: NewGrokTokenProvider(repo, nil)}

	proxyURL := svc.resolveProxyURL(context.Background(), account)
	require.Equal(t, account.Proxy.URL(), proxyURL)

	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", proxyURL))
	require.Equal(t, 1, upstream.count())
	require.Equal(t, []string{account.Proxy.URL()}, upstream.proxies)
}

type t16CatalogSequencedUpstream struct {
	mu           sync.Mutex
	calls        int
	firstStarted chan struct{}
	releaseFirst chan struct{}
}

func (u *t16CatalogSequencedUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	return u.respond(req)
}

func (u *t16CatalogSequencedUpstream) DoWithTLS(req *http.Request, _ string, _ int64, _ int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.respond(req)
}

func (u *t16CatalogSequencedUpstream) respond(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Path, "/models") {
		return nil, errors.New("unexpected non-catalog request")
	}
	u.mu.Lock()
	u.calls++
	call := u.calls
	u.mu.Unlock()
	body := `{"data":[{"model":"older"}]}`
	switch call {
	case 1:
		close(u.firstStarted)
		<-u.releaseFirst
	case 2:
		body = `{"data":[{"model":"newer"}]}`
	default:
		return nil, errors.New("unexpected extra catalog request")
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

// 上游 TestGrokCatalogBackgroundLateResultDoesNotOverwriteNewerSuccess。
func TestGrokT16ParityBackgroundLateResultDoesNotOverwriteNewerSuccess(t *testing.T) {
	// 后台刷新会先做 OAuth 可用性校验，因此用本地配额夹具再补 base_url。
	account := healthyGrokQuotaOAuthAccount(7611)
	account.Credentials["base_url"] = "https://cli-chat-proxy.grok.com/v1"
	repo := newGrokCatalogMemoryRepo(account)
	upstream := &t16CatalogSequencedUpstream{
		firstStarted: make(chan struct{}),
		releaseFirst: make(chan struct{}),
	}
	background := &GrokQuotaService{accountRepo: repo, httpUpstream: upstream}
	manual := &AccountTestService{
		cfg: upstreamModelSyncTestConfig(), httpUpstream: upstream, accountRepo: repo,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
	}

	stale, err := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	backgroundDone := make(chan string, 1)
	go func() {
		backgroundDone <- background.refreshGrokCatalog(context.Background(), stale, "access-token", "")
	}()

	select {
	case <-upstream.firstStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("older background catalog request did not start")
	}

	newer, err := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	catalog, err := manual.SyncUpstreamModelCatalog(context.Background(), newer)
	require.NoError(t, err)
	require.Equal(t, []string{"newer"}, catalog.Models)
	close(upstream.releaseFirst)

	select {
	case outcome := <-backgroundDone:
		require.Equal(t, grokCatalogStatusSuccess, outcome)
	case <-time.After(5 * time.Second):
		t.Fatal("older background catalog request did not finish")
	}

	snapshot := t16StoredCatalogSnapshot(t, repo, account.ID)
	require.Equal(t, []string{"newer"}, snapshot.Models)
	require.NotContains(t, snapshot.Models, "older")
}
