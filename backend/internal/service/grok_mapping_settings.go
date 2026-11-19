package service

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const defaultGrokMappingTextModel = xai.DefaultTextModel

func parseGrokMappingSettings(raw map[string]string, settings *SystemSettings) {
	settings.GrokDefaultTextModel = normalizeGrokMappingTextModel(raw[SettingKeyGrokDefaultTextModel])
	if settings.GrokDefaultTextModel == "" {
		settings.GrokDefaultTextModel = defaultGrokMappingTextModel
	}
	// Fail closed even before migration or if the existing value is malformed.
	settings.GrokCrossClientModelMapEnabled = strings.TrimSpace(raw[SettingKeyGrokCrossClientModelMapEnabled]) == "true"
}

func normalizeGrokMappingTextModel(model string) string {
	model = strings.TrimSpace(model)
	if model == "" {
		return defaultGrokMappingTextModel
	}
	if !xai.IsGrokTextResponsesModelID(model) {
		return ""
	}
	return xai.ResolveGrokTextResponsesModelID(model)
}

func buildGrokMappingSettingsUpdates(updates map[string]string, settings *SystemSettings) error {
	model := normalizeGrokMappingTextModel(settings.GrokDefaultTextModel)
	if model == "" {
		return infraerrors.BadRequest("INVALID_GROK_DEFAULT_TEXT_MODEL", "Grok default text model must be a supported Grok text model")
	}
	settings.GrokDefaultTextModel = model
	updates[SettingKeyGrokDefaultTextModel] = model
	updates[SettingKeyGrokCrossClientModelMapEnabled] = strconv.FormatBool(settings.GrokCrossClientModelMapEnabled)
	return nil
}

func publishGrokMappingSettings(settings *SystemSettings) {
	xai.SetRuntimeModelMappingOptions(xai.ModelMappingOptions{
		DefaultText:          settings.GrokDefaultTextModel,
		EnableCrossClientMap: settings.GrokCrossClientModelMapEnabled,
	})
}

// LoadGrokModelMappingSettings restores persisted policy before scheduling begins.
// Read-only admin settings endpoints do not publish possibly stale policies.
func (s *SettingService) LoadGrokModelMappingSettings(ctx context.Context) error {
	s.grokSettingsMu.Lock()
	defer s.grokSettingsMu.Unlock()
	raw, err := s.settingRepo.GetMultiple(ctx, []string{SettingKeyGrokDefaultTextModel, SettingKeyGrokCrossClientModelMapEnabled})
	if err != nil {
		return fmt.Errorf("get Grok model mapping settings: %w", err)
	}
	var settings SystemSettings
	parseGrokMappingSettings(raw, &settings)
	publishGrokMappingSettings(&settings)
	return nil
}

func (s *SettingService) persistSystemSettings(ctx context.Context, updates map[string]string, settings *SystemSettings) error {
	// Persist and publish in the same order even when administrators save concurrently.
	err := func() error {
		s.grokSettingsMu.Lock()
		defer s.grokSettingsMu.Unlock()
		if err := s.settingRepo.SetMultiple(ctx, updates); err != nil {
			return err
		}
		publishGrokMappingSettings(settings)
		return nil
	}()
	if err == nil {
		s.refreshCachedSettings(settings)
	}
	return err
}
