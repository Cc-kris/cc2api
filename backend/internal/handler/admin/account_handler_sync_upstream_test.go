//go:build unit

package admin

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSyncUpstreamModelsConfigurationFailureIsSafeAndAttributed(t *testing.T) {
	gin.SetMode(gin.TestMode)
	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	testService := service.NewAccountTestService(nil, nil, nil, nil, nil, nil, nil, nil)
	handler := &AccountHandler{adminService: newStubAdminService(), accountTestService: testService}
	router := gin.New()
	router.POST("/admin/accounts/:id/models/sync-upstream", handler.SyncUpstreamModels)
	request := httptest.NewRequest(http.MethodPost, "/admin/accounts/73/models/sync-upstream", nil)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, request)

	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "Upstream HTTP client is not configured")
	require.Contains(t, logs.String(), "sync_upstream_models_failed")
	require.Contains(t, logs.String(), "account_id=73")
}
