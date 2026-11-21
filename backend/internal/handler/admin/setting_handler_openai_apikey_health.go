package admin

import (
	"context"
	"fmt"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// OpenAIAPIKeyHealthBreakerSettingsRequest is the optional nested PUT body under
// openai_apikey_health_breaker_settings. Omitted fields keep the stored value.
type OpenAIAPIKeyHealthBreakerSettingsRequest struct {
	Enabled          *bool `json:"enabled"`
	WindowMinutes    *int  `json:"window_minutes"`
	FailureThreshold *int  `json:"failure_threshold"`
	CooldownMinutes  *int  `json:"cooldown_minutes"`
}

// loadOpenAIAPIKeyHealthBreakerDTO returns the stored breaker config for admin reads.
func (h *SettingHandler) loadOpenAIAPIKeyHealthBreakerDTO(ctx context.Context) (dto.OpenAIAPIKeyHealthBreakerSettings, error) {
	current, err := h.settingService.GetOpenAIAPIKeyHealthBreakerSettings(ctx)
	if err != nil {
		return dto.OpenAIAPIKeyHealthBreakerSettings{}, err
	}
	return breakerSettingsToDTO(current), nil
}

func breakerSettingsToDTO(s *service.OpenAIAPIKeyHealthBreakerSettings) dto.OpenAIAPIKeyHealthBreakerSettings {
	if s == nil {
		s = service.DefaultOpenAIAPIKeyHealthBreakerSettings()
	}
	return dto.OpenAIAPIKeyHealthBreakerSettings{
		Enabled:          s.Enabled,
		WindowMinutes:    s.WindowMinutes,
		FailureThreshold: s.FailureThreshold,
		CooldownMinutes:  s.CooldownMinutes,
	}
}

// mergeOpenAIAPIKeyHealthBreakerSettings applies the optional PUT fields over the
// stored value and rejects out-of-range numbers instead of clamping them.
func mergeOpenAIAPIKeyHealthBreakerSettings(current *service.OpenAIAPIKeyHealthBreakerSettings, req *OpenAIAPIKeyHealthBreakerSettingsRequest) (*service.OpenAIAPIKeyHealthBreakerSettings, error) {
	merged := *current
	if req.Enabled != nil {
		merged.Enabled = *req.Enabled
	}
	if req.WindowMinutes != nil {
		merged.WindowMinutes = *req.WindowMinutes
	}
	if req.FailureThreshold != nil {
		merged.FailureThreshold = *req.FailureThreshold
	}
	if req.CooldownMinutes != nil {
		merged.CooldownMinutes = *req.CooldownMinutes
	}
	if merged.WindowMinutes < 1 || merged.WindowMinutes > 60 {
		return nil, fmt.Errorf("window_minutes must be between 1 and 60")
	}
	if merged.FailureThreshold < 1 || merged.FailureThreshold > 10000 {
		return nil, fmt.Errorf("failure_threshold must be between 1 and 10000")
	}
	if merged.CooldownMinutes < 1 || merged.CooldownMinutes > 60 {
		return nil, fmt.Errorf("cooldown_minutes must be between 1 and 60")
	}
	return &merged, nil
}
