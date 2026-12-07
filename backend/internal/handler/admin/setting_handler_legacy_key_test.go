//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type legacyKeyAuditRepoStub struct {
	lastFilter *service.AuditLogFilter
	logs       []*service.AuditLog
	err        error
}

func (r *legacyKeyAuditRepoStub) BatchInsert(context.Context, []*service.AuditLog) (int64, error) {
	return 0, nil
}
func (r *legacyKeyAuditRepoStub) Insert(context.Context, *service.AuditLog) error {
	return nil
}
func (r *legacyKeyAuditRepoStub) List(_ context.Context, filter *service.AuditLogFilter) (*service.AuditLogList, error) {
	r.lastFilter = filter
	if r.err != nil {
		return nil, r.err
	}
	return &service.AuditLogList{Logs: r.logs, Total: len(r.logs), Page: 1, PageSize: 1}, nil
}
func (r *legacyKeyAuditRepoStub) GetByID(context.Context, int64) (*service.AuditLog, error) {
	return nil, service.ErrAuditLogNotFound
}
func (r *legacyKeyAuditRepoStub) Count(context.Context) (int64, error) { return 0, nil }
func (r *legacyKeyAuditRepoStub) TruncateAll(context.Context) error    { return nil }
func (r *legacyKeyAuditRepoStub) DeleteBefore(context.Context, time.Time, int) (int64, error) {
	return 0, nil
}

func TestGetAdminAPIKeyReturnsLegacySwitchAndLastUsedAt(t *testing.T) {
	gin.SetMode(gin.TestMode)
	lastUsed := time.Date(2026, 12, 7, 10, 30, 0, 0, time.UTC)

	repo := &settingHandlerRepoStub{
		values: map[string]string{
			service.SettingKeyAdminAPIKey:              "admin-0123456789abcdef",
			service.SettingKeyAdminAPIKeyLegacyEnabled: "false",
		},
	}
	svc := service.NewSettingService(repo, &config.Config{})
	h := NewSettingHandler(svc, nil, nil, nil, nil, nil, nil)
	auditRepo := &legacyKeyAuditRepoStub{
		logs: []*service.AuditLog{
			{
				ID:         42,
				CreatedAt:  lastUsed,
				AuthMethod: service.AuditAuthMethodAdminAPIKeyLegacy,
			},
		},
	}
	h.SetAuditLogService(service.NewAuditLogService(auditRepo, nil))

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/admin/settings/admin-api-key", nil)
	c.Set("auth_method", service.AuditAuthMethodJWT)
	c.Set(string(middleware.ContextKeyUserRole), service.RoleAdmin)

	h.GetAdminAPIKey(c)

	require.Equal(t, http.StatusOK, rec.Code)
	require.NotNil(t, auditRepo.lastFilter)
	require.Equal(t, service.AuditAuthMethodAdminAPIKeyLegacy, auditRepo.lastFilter.AuthMethod)
	require.Equal(t, 1, auditRepo.lastFilter.Page)
	require.Equal(t, 1, auditRepo.lastFilter.PageSize)

	var resp struct {
		Code int `json:"code"`
		Data struct {
			Exists                   bool       `json:"exists"`
			MaskedKey                string     `json:"masked_key"`
			AdminAPIKeyLegacyEnabled bool       `json:"admin_api_key_legacy_enabled"`
			LastUsedAt               *time.Time `json:"last_used_at"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.True(t, resp.Data.Exists)
	require.Equal(t, "admin-0123...cdef", resp.Data.MaskedKey)
	require.False(t, resp.Data.AdminAPIKeyLegacyEnabled)
	require.NotNil(t, resp.Data.LastUsedAt)
	require.True(t, lastUsed.Equal(*resp.Data.LastUsedAt))
}

func TestUpdateSettingsLegacyKeySwitchPreservedWhenOmitted(t *testing.T) {
	h, repo := newStepUpSwitchTestHandler(t, map[string]string{
		service.SettingKeyAdminAPIKeyLegacyEnabled: "false",
	})

	// Omitting admin_api_key_legacy_enabled preserves false
	rec := doUpdateSettings(t, h, map[string]any{"site_name": "Test"}, nil)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "false", repo.values[service.SettingKeyAdminAPIKeyLegacyEnabled])

	// Explicitly setting true updates it
	rec2 := doUpdateSettings(t, h, map[string]any{"admin_api_key_legacy_enabled": true}, nil)
	require.Equal(t, http.StatusOK, rec2.Code)
	require.Equal(t, "true", repo.values[service.SettingKeyAdminAPIKeyLegacyEnabled])
}
