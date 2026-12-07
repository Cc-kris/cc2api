package service

import (
	"context"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	ContentModerationEngineOpenAI = "openai"
)

type ContentModerationEngineConfig struct {
	BaseURL    string             `json:"base_url"`
	Model      string             `json:"model"`
	APIKeys    []string           `json:"api_keys,omitempty"`
	TimeoutMS  int                `json:"timeout_ms"`
	RetryCount int                `json:"retry_count"`
	Thresholds map[string]float64 `json:"thresholds"`
}

type UpdateContentModerationEngineInput struct {
	BaseURL            *string             `json:"base_url"`
	Model              *string             `json:"model"`
	APIKey             *string             `json:"api_key"`
	APIKeys            *[]string           `json:"api_keys"`
	APIKeysMode        string              `json:"api_keys_mode"`
	DeleteAPIKeyHashes *[]string           `json:"delete_api_key_hashes"`
	ClearAPIKey        bool                `json:"clear_api_key"`
	TimeoutMS          *int                `json:"timeout_ms"`
	RetryCount         *int                `json:"retry_count"`
	Thresholds         *map[string]float64 `json:"thresholds"`
}

type ContentModerationEngineMeta struct {
	Engine        string `json:"engine"`
	Model         string `json:"model"`
	RulesVersion  string `json:"rules_version"`
	SkippedImages int    `json:"skipped_images"`
}

func moderationEngine(engine string) string {
	engine = strings.TrimSpace(engine)
	if engine == "" {
		return ContentModerationEngineOpenAI
	}
	return engine
}

func validModerationEngine(engine string) bool {
	return moderationEngine(engine) == ContentModerationEngineOpenAI
}

func moderationEngineDefaults(_ string) *ContentModerationEngineConfig {
	return &ContentModerationEngineConfig{
		BaseURL:    defaultContentModerationBaseURL,
		Model:      defaultContentModerationModel,
		TimeoutMS:  defaultContentModerationTimeoutMS,
		RetryCount: defaultContentModerationRetryCount,
		Thresholds: ContentModerationDefaultThresholds(),
	}
}

func (cfg *ContentModerationConfig) engineProfile(_ string) *ContentModerationEngineConfig {
	p := ContentModerationEngineConfig{
		BaseURL:    cfg.BaseURL,
		Model:      cfg.Model,
		APIKeys:    cfg.apiKeys(),
		TimeoutMS:  cfg.TimeoutMS,
		RetryCount: cfg.RetryCount,
		Thresholds: cfg.Thresholds,
	}
	p.APIKeys = append([]string(nil), p.APIKeys...)
	p.Thresholds = cloneFloatMap(p.Thresholds)
	return &p
}

func (cfg *ContentModerationConfig) applyEngineProfile(p *ContentModerationEngineConfig) {
	cfg.BaseURL = p.BaseURL
	cfg.Model = p.Model
	cfg.APIKey = ""
	cfg.APIKeys = append([]string(nil), p.APIKeys...)
	cfg.TimeoutMS = p.TimeoutMS
	cfg.RetryCount = p.RetryCount
	cfg.Thresholds = cloneFloatMap(p.Thresholds)
}

func (cfg *ContentModerationConfig) effectiveEngine(engine string) *ContentModerationConfig {
	out := cloneContentModerationConfig(cfg)
	out.Engine = moderationEngine(engine)
	out.applyEngineProfile(cfg.engineProfile(out.Engine))
	return out
}

func (s *ContentModerationService) updateEngineProfile(ctx context.Context, cfg *ContentModerationConfig, engine string, input UpdateContentModerationEngineInput) error {
	if !validModerationEngine(engine) {
		return infraerrors.BadRequest("INVALID_CONTENT_MODERATION_ENGINE", "内容审计引擎无效")
	}
	engine = moderationEngine(engine)
	p := cfg.engineProfile(engine)
	defaults := moderationEngineDefaults(engine)
	if input.BaseURL != nil {
		p.BaseURL = strings.TrimSpace(*input.BaseURL)
		if p.BaseURL == "" {
			p.BaseURL = defaults.BaseURL
		}
	}
	if input.Model != nil {
		p.Model = strings.TrimSpace(*input.Model)
		if p.Model == "" {
			p.Model = defaults.Model
		}
	}
	if input.TimeoutMS != nil {
		p.TimeoutMS = *input.TimeoutMS
	}
	if input.RetryCount != nil {
		p.RetryCount = *input.RetryCount
	}
	if input.Thresholds != nil {
		p.Thresholds = mergeContentModerationThresholds(defaults.Thresholds, *input.Thresholds)
	}
	if input.ClearAPIKey {
		p.APIKeys = []string{}
	} else {
		mode := normalizeContentModerationAPIKeysMode(input.APIKeysMode)
		if input.DeleteAPIKeyHashes != nil && mode != contentModerationAPIKeysModeReplace {
			p.APIKeys = deleteModerationAPIKeysByHash(p.APIKeys, *input.DeleteAPIKeyHashes, engine)
		}
		if input.APIKeys != nil {
			if mode == contentModerationAPIKeysModeReplace {
				p.APIKeys = normalizeModerationAPIKeys(*input.APIKeys)
			} else {
				p.APIKeys = normalizeModerationAPIKeys(append(p.APIKeys, *input.APIKeys...))
			}
		}
		if input.APIKey != nil && strings.TrimSpace(*input.APIKey) != "" {
			p.APIKeys = normalizeModerationAPIKeys(append(p.APIKeys, *input.APIKey))
		}
	}
	check := cloneContentModerationConfig(cfg)
	check.Engine = engine
	check.applyEngineProfile(p)
	if err := s.validateConfig(ctx, check); err != nil {
		return err
	}
	p = &ContentModerationEngineConfig{
		BaseURL:    check.BaseURL,
		Model:      check.Model,
		APIKeys:    check.APIKeys,
		TimeoutMS:  check.TimeoutMS,
		RetryCount: check.RetryCount,
		Thresholds: check.Thresholds,
	}
	cfg.applyEngineProfile(p)
	return nil
}

func (s *ContentModerationService) engineConfigView(cfg *ContentModerationConfig) *ContentModerationConfigView {
	view := s.configView(cfg.effectiveEngine(cfg.Engine))
	view.EngineConfigs = map[string]*ContentModerationConfigView{
		ContentModerationEngineOpenAI: s.configView(cfg.effectiveEngine(ContentModerationEngineOpenAI)),
	}
	return view
}

func scopedModerationKeyHash(key string, engine ...string) string {
	if len(engine) > 0 {
		eng := moderationEngine(engine[0])
		if eng != ContentModerationEngineOpenAI {
			return moderationAPIKeyHash(eng + "\x00" + key)
		}
	}
	return moderationAPIKeyHash(key)
}

func moderationAttemptMeta(cfg *ContentModerationConfig) *ContentModerationEngineMeta {
	engine := ContentModerationEngineOpenAI
	if cfg != nil {
		engine = moderationEngine(cfg.Engine)
	}
	return &ContentModerationEngineMeta{Engine: engine}
}
