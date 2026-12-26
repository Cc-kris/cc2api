//go:build unit

package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// endpointMonitorRepo 只记录 Create 落库的 endpoint，其余方法空实现。
type endpointMonitorRepo struct {
	service.ChannelMonitorRepository
	created []*service.ChannelMonitor
}

func (r *endpointMonitorRepo) Create(_ context.Context, m *service.ChannelMonitor) error {
	copy := *m
	copy.ID = int64(len(r.created) + 1)
	r.created = append(r.created, &copy)
	return nil
}

// createMonitorWithEndpoint 走真实 handler + gin 绑定 + service 校验，
// 端点使用 RFC 5737 文档地址，避免任何真实出站。
func createMonitorWithEndpoint(t *testing.T, endpoint string) (*httptest.ResponseRecorder, *endpointMonitorRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	repo := &endpointMonitorRepo{}
	handler := NewChannelMonitorHandler(service.NewChannelMonitorService(repo, monitorAccountIDEncryptor{}, &monitorAccountIDAccounts{}), nil)
	router := gin.New()
	router.POST("/monitors", handler.Create)
	body := `{"name":"endpoint fixture","provider":"anthropic","endpoint":"` + endpoint +
		`","api_key":"synthetic-monitor-key","primary_model":"claude-haiku-4-5","interval_seconds":60}`
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/monitors", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, request)
	return recorder, repo
}

// TestChannelMonitorEndpointHTTPAcceptsBasePath 覆盖 V09-AC229：
// 带路径前缀的合法 https URL 必须能被保存，且落库值保留前缀。
func TestChannelMonitorEndpointHTTPAcceptsBasePath(t *testing.T) {
	recorder, repo := createMonitorWithEndpoint(t, "https://192.0.2.10/anthropic/v1")
	require.Equal(t, http.StatusCreated, recorder.Code, recorder.Body.String())
	require.Len(t, repo.created, 1)
	require.Equal(t, "https://192.0.2.10/anthropic/v1", repo.created[0].Endpoint)
}

// TestChannelMonitorEndpointHTTPRejectsMaliciousURLs 覆盖 V09-AC229 负例：
// userinfo / query / fragment / http / 内网地址一律 400，且零落库。
func TestChannelMonitorEndpointHTTPRejectsMaliciousURLs(t *testing.T) {
	for _, endpoint := range []string{
		"https://user:pass@192.0.2.10/anthropic",
		"https://192.0.2.10/anthropic?key=secret",
		"https://192.0.2.10/anthropic#frag",
		"http://192.0.2.10/anthropic",
		"https://127.0.0.1/anthropic",
		"https://10.1.2.3/anthropic",
		"https://169.254.169.254/anthropic",
	} {
		t.Run(endpoint, func(t *testing.T) {
			recorder, repo := createMonitorWithEndpoint(t, endpoint)
			require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
			require.Empty(t, repo.created)
		})
	}
}
