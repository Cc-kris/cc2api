package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ip"
	"github.com/Wei-Shaw/sub2api/internal/pkg/pagination"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type opsIPParityAPIKeyRepoStub struct {
	service.APIKeyRepository
	apiKey *service.APIKey
}

func (s *opsIPParityAPIKeyRepoStub) GetByKey(ctx context.Context, key string) (*service.APIKey, error) {
	if s.apiKey == nil || s.apiKey.Key != key {
		return nil, service.ErrAPIKeyNotFound
	}
	clone := *s.apiKey
	return &clone, nil
}

func (s *opsIPParityAPIKeyRepoStub) GetByKeyForAuth(ctx context.Context, key string) (*service.APIKey, error) {
	return s.GetByKey(ctx, key)
}

func (s *opsIPParityAPIKeyRepoStub) UpdateLastUsed(ctx context.Context, id int64, usedAt time.Time) error {
	return nil
}

func (s *opsIPParityAPIKeyRepoStub) ListByUserID(ctx context.Context, userID int64, params pagination.PaginationParams, _ service.APIKeyListFilters) ([]service.APIKey, *pagination.PaginationResult, error) {
	return nil, nil, nil
}

func TestOpsErrorLoggerAndAPIKeyACL_ResolveSameClientIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	resetOpsErrorLoggerStateForTest(t)
	t.Cleanup(func() {
		resetOpsErrorLoggerStateForTest(t)
	})

	t.Run("custom forwarded header matches between ACL and Ops error log", func(t *testing.T) {
		resetOpsErrorLoggerStateForTest(t)
		cfg := &config.Config{RunMode: config.RunModeStandard}
		cfg.SetForwardedClientIPSettings(true, []string{"CF-Connecting-IP"})

		// Allow only 10.0.0.1 so 5.6.7.8 is rejected by API Key ACL and logged by OpsErrorLogger.
		apiKey := &service.APIKey{
			ID:                  11,
			UserID:              22,
			Key:                 "sk-test-ip-parity",
			Status:              service.StatusActive,
			IPWhitelist:         []string{"10.0.0.1"},
			CompiledIPWhitelist: ip.CompileIPRules([]string{"10.0.0.1"}),
			User: &service.User{
				ID:      22,
				Status:  service.StatusActive,
				Balance: 10,
			},
		}
		apiKeySvc := service.NewAPIKeyService(&opsIPParityAPIKeyRepoStub{apiKey: apiKey}, nil, nil, nil, nil, nil, cfg)

		captured := make(chan *service.OpsInsertErrorLogInput, 1)
		ops := service.NewOpsService(&opsErrorLoggerRepoStub{
			insertErrorLogFn: func(ctx context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
				captured <- input
				return 1, nil
			},
		}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		r := gin.New()
		r.Use(middleware2.SessionBindingContext(cfg))
		r.Use(OpsErrorLoggerMiddleware(ops))
		r.Use(gin.HandlerFunc(middleware2.NewAPIKeyAuthMiddleware(apiKeySvc, nil, cfg)))
		r.POST("/v1/messages", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"ok": true})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer sk-test-ip-parity")
		req.Header.Set("CF-Connecting-IP", "5.6.7.8")
		req.Header.Set("X-Real-IP", "9.9.9.9")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusForbidden, rec.Code)
		var entry *service.OpsInsertErrorLogInput
		select {
		case entry = <-captured:
		case <-time.After(time.Second):
			t.Fatal("等待 ops error log 写入超时")
		}
		require.NotNil(t, entry)
		require.NotNil(t, entry.ClientIP)
		require.Equal(t, "5.6.7.8", *entry.ClientIP)
	})

	t.Run("trust forwarded disabled ignores spoofed headers in both ACL and Ops error log", func(t *testing.T) {
		resetOpsErrorLoggerStateForTest(t)
		cfg := &config.Config{RunMode: config.RunModeStandard}
		cfg.SetForwardedClientIPSettings(false, []string{"CF-Connecting-IP"})

		// Whitelist 5.6.7.8; since trust forwarded is off, peer IP 198.51.100.10 must be used and rejected.
		apiKey := &service.APIKey{
			ID:                  12,
			UserID:              23,
			Key:                 "sk-test-ip-spoof",
			Status:              service.StatusActive,
			IPWhitelist:         []string{"5.6.7.8"},
			CompiledIPWhitelist: ip.CompileIPRules([]string{"5.6.7.8"}),
			User: &service.User{
				ID:      23,
				Status:  service.StatusActive,
				Balance: 10,
			},
		}
		apiKeySvc := service.NewAPIKeyService(&opsIPParityAPIKeyRepoStub{apiKey: apiKey}, nil, nil, nil, nil, nil, cfg)

		captured := make(chan *service.OpsInsertErrorLogInput, 1)
		ops := service.NewOpsService(&opsErrorLoggerRepoStub{
			insertErrorLogFn: func(ctx context.Context, input *service.OpsInsertErrorLogInput) (int64, error) {
				captured <- input
				return 1, nil
			},
		}, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		r := gin.New()
		require.NoError(t, r.SetTrustedProxies(nil))
		r.Use(middleware2.SessionBindingContext(cfg))
		r.Use(OpsErrorLoggerMiddleware(ops))
		r.Use(gin.HandlerFunc(middleware2.NewAPIKeyAuthMiddleware(apiKeySvc, nil, cfg)))
		r.POST("/v1/messages", func(c *gin.Context) {
			c.JSON(http.StatusOK, gin.H{"ok": true})
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.RemoteAddr = "198.51.100.10:54321"
		req.Header.Set("Authorization", "Bearer sk-test-ip-spoof")
		req.Header.Set("CF-Connecting-IP", "5.6.7.8")
		req.Header.Set("X-Forwarded-For", "5.6.7.8")
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)

		require.Equal(t, http.StatusForbidden, rec.Code)
		var entry *service.OpsInsertErrorLogInput
		select {
		case entry = <-captured:
		case <-time.After(time.Second):
			t.Fatal("等待 ops error log 写入超时")
		}
		require.NotNil(t, entry)
		require.NotNil(t, entry.ClientIP)
		require.Equal(t, "198.51.100.10", *entry.ClientIP)
	})
}
