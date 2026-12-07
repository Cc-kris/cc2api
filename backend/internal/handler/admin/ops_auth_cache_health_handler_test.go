//go:build unit

package admin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestOpsHandlerGetAuthCacheInvalidationHealth(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("nil ops service returns 503", func(t *testing.T) {
		h := NewOpsHandler(nil)
		r := gin.New()
		r.GET("/api/v1/admin/ops/auth-cache-invalidation/health", h.GetAuthCacheInvalidationHealth)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/auth-cache-invalidation/health", nil))
		require.Equal(t, http.StatusServiceUnavailable, w.Code)
	})

	t.Run("returns health snapshot when monitoring enabled", func(t *testing.T) {
		cfg := &config.Config{
			Ops: config.OpsConfig{Enabled: true},
			APIKeyAuth: config.APIKeyAuthCacheConfig{
				LookupConcurrency: 32,
				InvalidAbuse: config.InvalidAuthAbuseConfig{
					Enabled:       true,
					Threshold:     120,
					WindowSeconds: 60,
					BlockSeconds:  60,
					Capacity:      16384,
				},
			},
		}
		apiKeySvc := service.NewAPIKeyService(nil, nil, nil, nil, nil, nil, cfg)
		apiKeySvc.RecordInvalidAuthFailure("203.0.113.10")
		opsSvc := service.NewOpsService(nil, nil, cfg, nil, nil, nil, nil, nil, nil, nil, nil)
		opsSvc.SetAuthCacheInvalidationHealthDeps(nil, apiKeySvc)

		h := NewOpsHandler(opsSvc)
		r := gin.New()
		r.GET("/api/v1/admin/ops/auth-cache-invalidation/health", h.GetAuthCacheInvalidationHealth)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/admin/ops/auth-cache-invalidation/health", nil))
		require.Equal(t, http.StatusOK, w.Code)

		var resp struct {
			Code int                                    `json:"code"`
			Data service.OpsAuthCacheInvalidationHealth `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.Equal(t, 32, resp.Data.Lookup.Capacity)
		require.True(t, resp.Data.InvalidAbuse.Enabled)
		require.Equal(t, int64(16384), resp.Data.InvalidAbuse.Capacity)
		require.Equal(t, int64(1), resp.Data.InvalidAbuse.Tracked)
		require.Equal(t, uint64(1), resp.Data.InvalidAbuse.Recorded)
	})
}
