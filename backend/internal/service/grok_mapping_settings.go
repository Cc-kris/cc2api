package service

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const defaultGrokMappingTextModel = xai.DefaultTextModel

const (
	GrokDefaultBaseURLModeAPI     = "api"
	GrokDefaultBaseURLModeUSEast1 = "us-east-1"
	GrokDefaultBaseURLModeUSWest2 = "us-west-2"
	GrokDefaultBaseURLModeEUWest1 = "eu-west-1"
	GrokDefaultBaseURLModeCLI     = "cli"
)

func normalizeGrokDefaultBaseURLMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case GrokDefaultBaseURLModeAPI:
		return GrokDefaultBaseURLModeAPI
	case GrokDefaultBaseURLModeUSEast1:
		return GrokDefaultBaseURLModeUSEast1
	case GrokDefaultBaseURLModeUSWest2:
		return GrokDefaultBaseURLModeUSWest2
	case GrokDefaultBaseURLModeEUWest1:
		return GrokDefaultBaseURLModeEUWest1
	case GrokDefaultBaseURLModeCLI:
		return GrokDefaultBaseURLModeCLI
	default:
		return GrokDefaultBaseURLModeCLI
	}
}

// GrokBaseURLForMode maps an operator-selectable mode to the upstream base URL
// used when an account has no explicit base_url. Media and voice endpoints are
// not affected: they resolve through GetGrokMediaBaseURL.
func GrokBaseURLForMode(mode string) string {
	switch normalizeGrokDefaultBaseURLMode(mode) {
	case GrokDefaultBaseURLModeAPI:
		return xai.DefaultBaseURL
	case GrokDefaultBaseURLModeUSEast1:
		return xai.DefaultUSEast1BaseURL
	case GrokDefaultBaseURLModeUSWest2:
		return xai.DefaultUSWest2BaseURL
	case GrokDefaultBaseURLModeEUWest1:
		return xai.DefaultEUWest1BaseURL
	default:
		return xai.DefaultCLIBaseURL
	}
}

func (s *SettingService) GetGrokDefaultBaseURLMode(ctx context.Context) string {
	if s == nil || s.settingRepo == nil {
		return GrokDefaultBaseURLModeCLI
	}
	dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gatewayForwardingDBTimeout)
	defer cancel()
	raw, err := s.settingRepo.GetValue(dbCtx, SettingKeyGrokDefaultBaseURLMode)
	if err != nil {
		return GrokDefaultBaseURLModeCLI
	}
	return normalizeGrokDefaultBaseURLMode(raw)
}

func (s *SettingService) GetGrokDefaultBaseURL(ctx context.Context) string {
	return GrokBaseURLForMode(s.GetGrokDefaultBaseURLMode(ctx))
}

// ResolveGrokBaseURL applies the operator default mode to accounts without an
// explicit base_url. Explicit account endpoints (official or custom relay) win.
func (s *SettingService) ResolveGrokBaseURL(ctx context.Context, account *Account) string {
	def := xai.DefaultCLIBaseURL
	if s != nil {
		def = s.GetGrokDefaultBaseURL(ctx)
	}
	if account == nil {
		return def
	}
	return account.GetGrokBaseURLOr(def)
}

func parseGrokMappingSettings(raw map[string]string, settings *SystemSettings) {
	settings.GrokDefaultTextModel = normalizeGrokMappingTextModel(raw[SettingKeyGrokDefaultTextModel])
	if settings.GrokDefaultTextModel == "" {
		settings.GrokDefaultTextModel = defaultGrokMappingTextModel
	}
	// Fail closed even before migration or if the existing value is malformed.
	settings.GrokCrossClientModelMapEnabled = strings.TrimSpace(raw[SettingKeyGrokCrossClientModelMapEnabled]) == "true"
	settings.GrokDefaultBaseURLMode = normalizeGrokDefaultBaseURLMode(raw[SettingKeyGrokDefaultBaseURLMode])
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
	mode := normalizeGrokDefaultBaseURLMode(settings.GrokDefaultBaseURLMode)
	settings.GrokDefaultBaseURLMode = mode
	updates[SettingKeyGrokDefaultBaseURLMode] = mode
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
	dbCtx, cancel := context.WithTimeout(ctx, gatewayForwardingDBTimeout)
	defer cancel()
	keys := []string{SettingKeyGrokDefaultTextModel, SettingKeyGrokCrossClientModelMapEnabled}
	raw, err := s.settingRepo.GetMultiple(dbCtx, keys)
	if err != nil {
		return fmt.Errorf("get Grok model mapping settings: %w", err)
	}
	const legacyDefault = "grok-4.5"
	stored := raw[SettingKeyGrokDefaultTextModel]
	if repo, ok := s.settingRepo.(interface {
		CompareAndSwapValue(context.Context, string, string, string) (bool, error)
	}); ok && strings.TrimSpace(stored) == legacyDefault {
		changed, migrateErr := repo.CompareAndSwapValue(dbCtx, SettingKeyGrokDefaultTextModel, stored, defaultGrokMappingTextModel)
		switch {
		case migrateErr != nil:
			slog.Warn("Could not migrate the legacy Grok default text model")
		case changed:
			raw[SettingKeyGrokDefaultTextModel] = defaultGrokMappingTextModel
		default:
			latest, readErr := s.settingRepo.GetMultiple(dbCtx, keys)
			if readErr != nil {
				return fmt.Errorf("reload Grok model mapping settings: %w", readErr)
			}
			raw = latest
		}
	}
	var settings SystemSettings
	parseGrokMappingSettings(raw, &settings)
	publishGrokMappingSettings(&settings)
	return nil
}

func (s *SettingService) persistSystemSettings(ctx context.Context, updates map[string]string, settings *SystemSettings, omitted OmittedSettingKeys) error {
	return s.persistSystemSettingsWithWriter(ctx, updates, settings, omitted, nil)
}

func (s *SettingService) persistSystemSettingsWithWriter(
	ctx context.Context,
	updates map[string]string,
	settings *SystemSettings,
	omitted OmittedSettingKeys,
	writeFn func(ctx context.Context, updates map[string]string) error,
) error {
	// Persist and publish in the same order even when administrators save concurrently.
	err := func() error {
		s.grokSettingsMu.Lock()
		defer s.grokSettingsMu.Unlock()
		if writeFn != nil {
			if err := writeFn(ctx, updates); err != nil {
				return err
			}
		} else if err := s.settingRepo.SetMultiple(ctx, updates); err != nil {
			return err
		}
		if len(omitted) == 0 {
			publishGrokMappingSettings(settings)
		}
		return nil
	}()
	if err != nil {
		return err
	}
	s.refreshCachedSettingsAfterWrite(ctx, settings, omitted)
	return nil
}
