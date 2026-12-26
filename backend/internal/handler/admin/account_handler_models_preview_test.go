//go:build unit

package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

const modelPreviewPath = "/api/v1/admin/accounts/models/sync-upstream-preview"

// Any call to a saved-account API (including a write) panics via the nil embed.
type previewAdmin struct {
	service.AdminService
	reads int
}

func (a *previewAdmin) GetProxy(_ context.Context, _ int64) (*service.Proxy, error) {
	a.reads++
	return nil, errors.New("http://proxy-user:proxy-password@proxy.example Bearer reflected-token")
}

func TestSyncUpstreamModelsPreviewContractAndRedaction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	admin := &previewAdmin{}
	h := &AccountHandler{adminService: admin, accountTestService: service.NewAccountTestService(nil, nil, nil, nil, nil, nil, &config.Config{}, nil)}
	r := gin.New()
	r.POST(modelPreviewPath, h.SyncUpstreamModelsPreview)
	for _, tc := range []struct{ body, reason string }{
		{`{"api_key":"preview-secret"`, "invalid_request"},
		{`{"api_key":"preview-secret"} {}`, "invalid_request"},
		{`{"api_key":"preview-secret","credentials":{"authorization":"Bearer reflected-token"}}`, "invalid_request"},
		{`{"api_key":"preview-secret","proxy_id":"bad"}`, "invalid_request"},
		{`{"api_key":"preview-secret","type":"apikey","platform":"deepseek","proxy_id":7}`, "unsupported"},
		{`{"api_key":"preview-secret","type":"oauth","platform":"openai"}`, "unsupported"},
		{`{"type":"apikey","platform":"openai"}`, "configuration"},
		{`{"api_key":"preview-secret","type":"apikey","platform":"openai","base_url":"https://proxy-user:proxy-password@api.example"}`, "configuration"},
		{`{"api_key":"preview-secret","type":"apikey","platform":"grok","proxy_id":0}`, "configuration"},
		{`{"api_key":"preview-secret","type":"apikey","platform":"openai","model_mapping":{"a":"b"},"proxy_id":7}`, "configuration"},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", modelPreviewPath, strings.NewReader(tc.body)))
		require.Equal(t, 400, w.Code)
		var body struct {
			Code    int
			Reason  string
			Message string
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		require.Equal(t, 400, body.Code)
		require.Equal(t, tc.reason, body.Reason)
		require.NotEmpty(t, body.Message)
		assertPreviewNoSecrets(t, w.Body.String())
	}
	require.Equal(t, 1, admin.reads)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	writeModelPreviewResult(c, &service.UpstreamModelCatalog{Models: []string{"abc", "def"}}, nil)
	require.Equal(t, 200, w.Code)
	require.JSONEq(t, `{"code":0,"message":"success","data":{"models":["abc","def"]}}`, w.Body.String())
	for _, err := range []error{errors.New("preview-secret"), &service.UpstreamModelSyncError{Kind: service.UpstreamModelSyncErrorUpstream, Message: "Bearer reflected-token", Err: errors.New("proxy-password preview-secret")}} {
		w = httptest.NewRecorder()
		c, _ = gin.CreateTestContext(w)
		writeModelPreviewResult(c, nil, err)
		require.Equal(t, 502, w.Code)
		require.JSONEq(t, `{"code":502,"reason":"upstream","message":"Failed to preview upstream models"}`, w.Body.String())
		assertPreviewNoSecrets(t, w.Body.String())
	}
	require.Contains(t, logs.String(), "upstream_model_preview_failed")
	assertPreviewNoSecrets(t, logs.String())
}

func assertPreviewNoSecrets(t *testing.T, text string) {
	t.Helper()
	for _, secret := range []string{"preview-secret", "Bearer", "reflected-token", "proxy-user", "proxy-password"} {
		require.NotContains(t, text, secret)
	}
}

func TestModelPreviewRestrictedBeforeDecodeOrService(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := &AccountHandler{}
	for _, scoped := range []bool{false, true} {
		r := gin.New()
		if scoped {
			r.Use(h.ScopedAdminKeyAccounts)
		}
		r.POST(modelPreviewPath, h.SyncUpstreamModelsPreview)
		req := httptest.NewRequest("POST", modelPreviewPath, strings.NewReader("invalid"))
		req = req.WithContext(adminaccess.WithPrincipal(req.Context(), &adminaccess.Principal{}))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, 403, w.Code)
		require.Contains(t, w.Body.String(), `"code":"FORBIDDEN"`)
	}
}
