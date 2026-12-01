package admin

import (
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/gin-gonic/gin"
)

const openAIAPIKeyHealthBreakerAuditField = "openai_apikey_health_breaker_settings"

// GetOpenAIAPIKeyHealthBreakerSettings returns the canonical breaker config.
// GET /api/v1/admin/settings/openai-apikey-health-breaker
func (h *SettingHandler) GetOpenAIAPIKeyHealthBreakerSettings(c *gin.Context) {
	value, err := h.loadOpenAIAPIKeyHealthBreakerDTO(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, value)
}

// UpdateOpenAIAPIKeyHealthBreakerSettings applies a partial update. Omitted or null
// fields keep the stored value. Invalid input writes nothing. A no-op writes nothing
// and is not audited.
// PUT /api/v1/admin/settings/openai-apikey-health-breaker
func (h *SettingHandler) UpdateOpenAIAPIKeyHealthBreakerSettings(c *gin.Context) {
	var req OpenAIAPIKeyHealthBreakerSettingsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	current, err := h.settingService.GetOpenAIAPIKeyHealthBreakerSettingsFresh(c.Request.Context())
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	merged, err := mergeOpenAIAPIKeyHealthBreakerSettings(current, &req)
	if err != nil {
		response.BadRequest(c, err.Error())
		return
	}
	if *current == *merged {
		response.Success(c, breakerSettingsToDTO(merged))
		return
	}

	// The service write touches only the breaker key and drops the runtime cache on success.
	if err := h.settingService.UpdateOpenAIAPIKeyHealthBreakerSettings(c.Request.Context(), merged); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	h.auditOpenAIAPIKeyHealthBreakerUpdate(c)
	response.Success(c, breakerSettingsToDTO(merged))
}

// auditOpenAIAPIKeyHealthBreakerUpdate records the changed field name only.
func (h *SettingHandler) auditOpenAIAPIKeyHealthBreakerUpdate(c *gin.Context) {
	subject, _ := middleware.GetAuthSubjectFromContext(c)
	role, _ := middleware.GetUserRoleFromContext(c)
	slog.Info("settings updated",
		"audit", true,
		"user_id", subject.UserID,
		"role", role,
		"changed", []string{openAIAPIKeyHealthBreakerAuditField},
	)
}
