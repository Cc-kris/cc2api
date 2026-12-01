package admin

import (
	"context"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
)

// breakerSettingsForResponse returns the stored breaker config for GET and PUT
// responses. A read failure falls back to the source defaults so the settings
// page still renders.
func (h *SettingHandler) breakerSettingsForResponse(ctx context.Context) dto.OpenAIAPIKeyHealthBreakerSettings {
	value, err := h.loadOpenAIAPIKeyHealthBreakerDTO(ctx)
	if err != nil {
		return breakerSettingsToDTO(nil)
	}
	return value
}
