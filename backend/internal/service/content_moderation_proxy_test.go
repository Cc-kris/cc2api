package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	"github.com/stretchr/testify/require"
)

// contentModerationTestProxyRepo 仅实现审计代理路径用到的 GetByID，其余方法不应被调用。
type contentModerationTestProxyRepo struct {
	proxies    map[int64]*Proxy
	getByIDErr error
	getCalls   atomic.Int64
}

func (r *contentModerationTestProxyRepo) GetByID(ctx context.Context, id int64) (*Proxy, error) {
	r.getCalls.Add(1)
	if r.getByIDErr != nil {
		return nil, r.getByIDErr
	}
	if px, ok := r.proxies[id]; ok {
		return px, nil
	}
	return nil, errors.New("proxy not found")
}

func (r *contentModerationTestProxyRepo) Create(ctx context.Context, proxy *Proxy) error {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) ListByIDs(ctx context.Context, ids []int64) ([]Proxy, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) Update(ctx context.Context, proxy *Proxy) error {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) Delete(ctx context.Context, id int64) error {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) List(ctx context.Context, params pagination.PaginationParams) ([]Proxy, *pagination.PaginationResult, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) ListWithFilters(ctx context.Context, params pagination.PaginationParams, protocol, status, search string) ([]Proxy, *pagination.PaginationResult, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) ListWithFiltersAndAccountCount(ctx context.Context, params pagination.PaginationParams, protocol, status, search string) ([]ProxyWithAccountCount, *pagination.PaginationResult, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) ListActive(ctx context.Context) ([]Proxy, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) ListActiveWithAccountCount(ctx context.Context) ([]ProxyWithAccountCount, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) ExistsByHostPortAuth(ctx context.Context, host string, port int, username, password string) (bool, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) CountAccountsByProxyID(ctx context.Context, proxyID int64) (int64, error) {
	panic("not implemented")
}

func (r *contentModerationTestProxyRepo) ListAccountSummariesByProxyID(ctx context.Context, proxyID int64) ([]ProxyAccountSummary, error) {
	panic("not implemented")
}

func moderationProxyIDPtr(v int64) *int64 { return &v }

// 审计请求必须真正经过配置的代理发出。
func TestContentModerationCallRoutesThroughProxy(t *testing.T) {
	var proxied atomic.Int64
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.RequestURI, "http://moderation-proxy-test.invalid") {
			t.Errorf("expected absolute-URI proxy request, got %q", r.RequestURI)
		}
		proxied.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{Results: []moderationAPIResult{{Flagged: false}}})
	}))
	defer proxySrv.Close()

	proxyAddr := strings.TrimPrefix(proxySrv.URL, "http://")
	host, portStr, ok := strings.Cut(proxyAddr, ":")
	require.True(t, ok)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)

	proxyRepo := &contentModerationTestProxyRepo{proxies: map[int64]*Proxy{
		7: {ID: 7, Name: "audit-proxy", Protocol: "http", Host: host, Port: port, Status: StatusActive},
	}}
	svc := NewContentModerationService(nil, nil, nil, nil, nil, proxyRepo, nil, nil)

	cfg := defaultContentModerationConfig()
	cfg.BaseURL = "http://moderation-proxy-test.invalid"
	cfg.ProxyID = moderationProxyIDPtr(7)
	cfg.normalize()

	httpStatus := 0
	_, err = svc.callModerationOnceWithInput(context.Background(), cfg, "sk-test", "hello", &httpStatus)
	require.NoError(t, err)
	require.Greater(t, proxied.Load(), int64(0))
}

// 代理解析失败必须报错，而不是静默回退直连。
func TestContentModerationProxyResolveFailureDoesNotFallBackToDirect(t *testing.T) {
	var direct atomic.Int64
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{Results: []moderationAPIResult{{Flagged: false}}})
	}))
	defer directSrv.Close()

	proxyRepo := &contentModerationTestProxyRepo{getByIDErr: errors.New("proxy deleted")}
	svc := NewContentModerationService(nil, nil, nil, nil, nil, proxyRepo, nil, nil)

	cfg := defaultContentModerationConfig()
	cfg.BaseURL = directSrv.URL
	cfg.ProxyID = moderationProxyIDPtr(9)
	cfg.normalize()

	httpStatus := 0
	_, err := svc.callModerationOnceWithInput(context.Background(), cfg, "sk-test", "hello", &httpStatus)
	require.Error(t, err)
	require.Contains(t, err.Error(), "resolve moderation proxy")
	require.Zero(t, direct.Load())
}

// 代理 URL 解析结果按 TTL 缓存，保存配置立即失效，且日志不含凭据或完整代理 URL。
func TestContentModerationProxyURLResolutionCachedAndInvalidatedOnSave(t *testing.T) {
	var slogOutput bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&slogOutput, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previousLogger)
	})

	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{}}
	proxyRepo := &contentModerationTestProxyRepo{proxies: map[int64]*Proxy{
		3: {ID: 3, Name: "p", Protocol: "http", Host: "127.0.0.1", Port: 8080, Username: "secret-user", Password: "secret-password", Status: StatusDisabled},
	}}
	svc := NewContentModerationService(settingRepo, nil, nil, nil, nil, proxyRepo, nil, nil)

	for i := 0; i < 5; i++ {
		_, err := svc.resolveModerationProxyURL(context.Background(), 3)
		require.NoError(t, err)
	}
	require.Equal(t, int64(1), proxyRepo.getCalls.Load())
	require.Contains(t, slogOutput.String(), "content_moderation.proxy_enabled")
	require.Contains(t, slogOutput.String(), "content_moderation.proxy_not_active")
	require.NotContains(t, slogOutput.String(), "secret-user")
	require.NotContains(t, slogOutput.String(), "secret-password")

	// UpdateConfig 立即清缓存。
	_, err := svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{ProxyID: moderationProxyIDPtr(3)})
	require.NoError(t, err)
	before := proxyRepo.getCalls.Load()
	_, err = svc.resolveModerationProxyURL(context.Background(), 3)
	require.NoError(t, err)
	require.Equal(t, before+1, proxyRepo.getCalls.Load())
}

// UpdateConfig 的 proxy_id 语义：>0 设置、nil 保持、<=0 清除；配置视图回显。
func TestContentModerationUpdateConfigProxyIDSemantics(t *testing.T) {
	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{}}
	proxyRepo := &contentModerationTestProxyRepo{proxies: map[int64]*Proxy{
		5: {ID: 5, Name: "p", Protocol: "http", Host: "127.0.0.1", Port: 8080, Status: StatusActive},
	}}
	svc := NewContentModerationService(settingRepo, nil, nil, nil, nil, proxyRepo, nil, nil)
	ctx := context.Background()

	view, err := svc.UpdateConfig(ctx, UpdateContentModerationConfigInput{ProxyID: moderationProxyIDPtr(5)})
	require.NoError(t, err)
	require.NotNil(t, view.ProxyID)
	require.Equal(t, int64(5), *view.ProxyID)

	// nil 表示不修改，代理保持不变。
	enabled := true
	view, err = svc.UpdateConfig(ctx, UpdateContentModerationConfigInput{Enabled: &enabled})
	require.NoError(t, err)
	require.NotNil(t, view.ProxyID)
	require.Equal(t, int64(5), *view.ProxyID)

	// 0 表示清除，恢复直连。
	view, err = svc.UpdateConfig(ctx, UpdateContentModerationConfigInput{ProxyID: moderationProxyIDPtr(0)})
	require.NoError(t, err)
	require.Nil(t, view.ProxyID)

	// 不存在的代理必须被校验拒绝。
	_, err = svc.UpdateConfig(ctx, UpdateContentModerationConfigInput{ProxyID: moderationProxyIDPtr(404)})
	require.Error(t, err)
}

// TestAPIKeys 的 proxy_id 语义：nil 沿用已保存配置的代理；0 强制直连；>0 指定代理。
func TestContentModerationTestAPIKeysProxySemantics(t *testing.T) {
	var proxied atomic.Int64
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{Results: []moderationAPIResult{{Flagged: false}}})
	}))
	defer proxySrv.Close()
	proxyAddr := strings.TrimPrefix(proxySrv.URL, "http://")
	host, portStr, _ := strings.Cut(proxyAddr, ":")
	port, _ := strconv.Atoi(portStr)

	savedCfg := defaultContentModerationConfig()
	savedCfg.BaseURL = "http://moderation-proxy-test.invalid"
	savedCfg.ProxyID = moderationProxyIDPtr(7)
	savedCfg.APIKeys = []string{"sk-saved"}
	rawCfg, err := json.Marshal(savedCfg)
	require.NoError(t, err)

	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyContentModerationConfig: string(rawCfg),
	}}
	proxyRepo := &contentModerationTestProxyRepo{proxies: map[int64]*Proxy{
		7: {ID: 7, Name: "audit-proxy", Protocol: "http", Host: host, Port: port, Status: StatusActive},
	}}
	svc := NewContentModerationService(settingRepo, nil, nil, nil, nil, proxyRepo, nil, nil)

	// nil：沿用已保存配置的代理，测试请求应经过代理成功。
	result, err := svc.TestAPIKeys(context.Background(), TestContentModerationAPIKeysInput{APIKeys: []string{"sk-input"}})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	require.NotEqual(t, "error", result.Items[0].Status)
	require.Greater(t, proxied.Load(), int64(0))

	// 0：强制直连；BaseURL 指向本地可直连服务器，应成功且不再经过代理。
	var direct atomic.Int64
	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(moderationAPIResponse{Results: []moderationAPIResult{{Flagged: false}}})
	}))
	defer directSrv.Close()

	before := proxied.Load()
	result, err = svc.TestAPIKeys(context.Background(), TestContentModerationAPIKeysInput{
		APIKeys: []string{"sk-input"},
		BaseURL: directSrv.URL,
		ProxyID: moderationProxyIDPtr(0),
	})
	require.NoError(t, err)
	require.Len(t, result.Items, 1)
	require.NotEqual(t, "error", result.Items[0].Status)
	require.Greater(t, direct.Load(), int64(0))
	require.Equal(t, before, proxied.Load())
}
