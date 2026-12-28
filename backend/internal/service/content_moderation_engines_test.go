package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/stretchr/testify/require"
)

func TestContentModerationEngineProfilesPreserveLegacyAndModelFilter(t *testing.T) {
	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyContentModerationConfig: `{"enabled":true,"mode":"pre_block","base_url":"http://moderation.invalid","model":"omni-moderation-latest","api_key":"sk-legacy-1234","thresholds":{"sexual":0.65},"auto_ban_enabled":true,"model_filter":{"type":"include","models":["gpt-5.4"]}}`,
	}}
	svc := NewContentModerationService(settingRepo, nil, nil, nil, nil, nil, nil, nil)

	view, err := svc.GetConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, ContentModerationEngineOpenAI, view.Engine)
	require.Equal(t, ContentModerationModelFilterInclude, view.ModelFilter.Type)
	require.Equal(t, []string{"gpt-5.4"}, view.ModelFilter.Models)
	require.Contains(t, view.EngineConfigs, ContentModerationEngineOpenAI)
	require.Contains(t, view.EngineConfigs, ContentModerationEngineTypeSafe)
	require.Equal(t, 0.8, view.EngineConfigs[ContentModerationEngineTypeSafe].Thresholds["sexual"])
	require.True(t, view.EngineConfigs[ContentModerationEngineOpenAI].APIKeyConfigured)
	require.Equal(t, []string{"********1234"}, view.EngineConfigs[ContentModerationEngineOpenAI].APIKeyMasks)

	// Switch to typesafe engine and configure independent profile.
	engine := ContentModerationEngineTypeSafe
	base := "https://typesafe.example"
	model := "jev-test"
	keys := []string{"new-typesafe-key"}
	thresholds := map[string]float64{"sexual": 0.92}
	updated, err := svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{
		Engine:     &engine,
		BaseURL:    &base,
		Model:      &model,
		APIKeys:    &keys,
		Thresholds: &thresholds,
	})
	require.NoError(t, err)
	require.Equal(t, ContentModerationEngineTypeSafe, updated.Engine)
	require.Equal(t, base, updated.BaseURL)
	require.Equal(t, 0.92, updated.Thresholds["sexual"])
	require.True(t, updated.AutoBanEnabled)
	require.Equal(t, ContentModerationModePreBlock, updated.Mode)
	require.Equal(t, ContentModerationModelFilterInclude, updated.ModelFilter.Type)
	require.Equal(t, []string{"gpt-5.4"}, updated.ModelFilter.Models)

	var stored ContentModerationConfig
	require.NoError(t, json.Unmarshal([]byte(settingRepo.values[SettingKeyContentModerationConfig]), &stored))
	require.Equal(t, "http://moderation.invalid", stored.BaseURL)
	require.Equal(t, []string{"sk-legacy-1234"}, stored.APIKeys)
	require.NotNil(t, stored.TypeSafe)
	require.Equal(t, keys, stored.TypeSafe.APIKeys)

	rawView, err := json.Marshal(updated)
	require.NoError(t, err)
	require.NotContains(t, string(rawView), "sk-legacy-1234")
	require.NotContains(t, string(rawView), "new-typesafe-key")

	// Switch back to openai: original openai profile intact, typesafe preserved in engine_configs.
	engine = ContentModerationEngineOpenAI
	updated, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine})
	require.NoError(t, err)
	require.Equal(t, "omni-moderation-latest", updated.Model)
	require.Equal(t, 0.65, updated.Thresholds["sexual"])
	require.Equal(t, "jev-test", updated.EngineConfigs[ContentModerationEngineTypeSafe].Model)

	// Clearing typesafe keys via engine_configs does not touch openai keys.
	engine = ContentModerationEngineTypeSafe
	updated, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{
		Engine: &engine,
		EngineConfigs: map[string]UpdateContentModerationEngineInput{
			ContentModerationEngineTypeSafe: {ClearAPIKey: true},
		},
	})
	require.NoError(t, err)
	require.Zero(t, updated.APIKeyCount)
	require.Equal(t, 1, updated.EngineConfigs[ContentModerationEngineOpenAI].APIKeyCount)
}

func TestContentModerationRejectsUnknownEngine(t *testing.T) {
	svc := NewContentModerationService(&contentModerationTestSettingRepo{values: map[string]string{}}, nil, nil, nil, nil, nil, nil, nil)

	invalid := "custom_engine"
	_, err := svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{
		Engine: &invalid,
	})
	require.Error(t, err)

	_, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{
		EngineConfigs: map[string]UpdateContentModerationEngineInput{
			invalid: {},
		},
	})
	require.Error(t, err)

	_, err = svc.TestAPIKeys(context.Background(), TestContentModerationAPIKeysInput{
		Engine: invalid,
	})
	require.Error(t, err)

	// Stored config with unsupported engine is also rejected.
	badSvc := NewContentModerationService(&contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyContentModerationConfig: `{"engine":"custom_engine"}`,
	}}, nil, nil, nil, nil, nil, nil, nil)
	_, err = badSvc.GetConfig(context.Background())
	require.Error(t, err)
}

func TestContentModerationEngineThresholdDefaultsAreIndependent(t *testing.T) {
	first := moderationEngineDefaults(ContentModerationEngineOpenAI)
	second := moderationEngineDefaults(ContentModerationEngineOpenAI)
	first.Thresholds["sexual"] = 0.12
	require.NotEqual(t, first.Thresholds["sexual"], second.Thresholds["sexual"])

	ts := moderationEngineDefaults(ContentModerationEngineTypeSafe)
	require.Equal(t, 0.8, ts.Thresholds["sexual"])
	require.NotEqual(t, second.Thresholds["sexual"], ts.Thresholds["sexual"])
}

func TestContentModerationTypeSafeAllCategoriesAndImages(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		require.Equal(t, "/v1/systemone", r.URL.Path)
		var request typesafe.Request
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		require.Equal(t, "需要审核的文字", request.State)
		require.Len(t, request.Questions, 13)
		answers := map[string]any{}
		for _, category := range ContentModerationCategories() {
			q, ok := request.Questions[category]
			require.True(t, ok)
			require.NotEmpty(t, q.Instructions)
			require.Equal(t, "noul", q.Type)
			answers[category] = map[string]any{"type": "noul", "noul": 0.1}
		}
		answers["sexual"] = map[string]any{"type": "noul", "noul": 0.9}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": "jev-fixed", "answers": answers}))
	}))
	defer server.Close()
	cfg := defaultContentModerationConfig()
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.BaseURL = server.URL
	cfg.Model = "jev-latest"
	cfg.APIKeys = []string{"test-key"}
	s := &ContentModerationService{httpClient: server.Client()}
	content := ContentModerationInput{Text: "需要审核的文字", Images: []string{"https://private.invalid/image.png"}}
	result, err := s.callModeration(context.Background(), cfg, content.ModerationInput())
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load())
	require.Len(t, result.CategoryScores, 13)
	require.Equal(t, &ContentModerationEngineMeta{Engine: ContentModerationEngineTypeSafe, Model: "jev-fixed", RulesVersion: TypeSafeModerationRulesVersion, SkippedImages: 1}, result.EngineMeta)
	trial := buildContentModerationTestAuditResult(result, cfg.Thresholds)
	require.Equal(t, result.EngineMeta, trial.EngineMeta)
	_, err = s.callModeration(context.Background(), cfg, ContentModerationInput{Images: content.Images}.ModerationInput())
	require.ErrorContains(t, err, "no text to audit")
	require.Equal(t, int32(1), calls.Load())
}

func TestContentModerationTypeSafeFailureOpenAndKeyIsolation(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(429) }))
	defer server.Close()
	repo := &contentModerationTestRepo{}
	s := &ContentModerationService{httpClient: server.Client(), repo: repo}
	cfg := defaultContentModerationConfig()
	cfg.Engine = ContentModerationEngineTypeSafe
	cfg.BaseURL = server.URL
	cfg.APIKeys = []string{"shared-key"}
	cfg.RecordNonHits = true
	decision := s.checkSync(context.Background(), ContentModerationCheckInput{UserID: 123, Model: "business-model", Provider: "business-provider"}, cfg, ContentModerationInput{Text: "normal text"}, "hash", nil, true)
	require.True(t, decision.Allowed)
	require.False(t, decision.Flagged)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, "error", repo.logs[0].Action)
	require.False(t, repo.logs[0].Flagged)
	require.Equal(t, "business-model", repo.logs[0].Model)
	require.Equal(t, "business-provider", repo.logs[0].Provider)
	require.Equal(t, ContentModerationEngineTypeSafe, repo.logs[0].EngineMeta.Engine)
	require.Empty(t, repo.logs[0].EngineMeta.Model)
	require.Equal(t, TypeSafeModerationRulesVersion, repo.logs[0].EngineMeta.RulesVersion)
	require.True(t, s.isAPIKeyFrozen("shared-key", time.Now(), ContentModerationEngineTypeSafe))
	require.False(t, s.isAPIKeyFrozen("shared-key", time.Now(), ContentModerationEngineOpenAI))
	require.Equal(t, "frozen", s.apiKeyStatuses(cfg.APIKeys, ContentModerationEngineTypeSafe)[0].Status)
	require.Equal(t, "unknown", s.apiKeyStatuses(cfg.APIKeys, ContentModerationEngineOpenAI)[0].Status)
	_, ok := s.nextUsableAPIKey(cfg)
	require.False(t, ok)
}

func TestContentModerationTypeSafeTestDoesNotSwitchActiveEngine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "Bearer typesafe-key", r.Header.Get("Authorization"))
		require.Equal(t, "/v1/systemone", r.URL.Path)
		answers := map[string]any{}
		for _, k := range ContentModerationCategories() {
			answers[k] = map[string]any{"type": "noul", "noul": 0.4}
		}
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": "jev-test", "answers": answers}))
	}))
	defer server.Close()
	repo := &contentModerationTestSettingRepo{values: map[string]string{}}
	cfg := defaultContentModerationConfig()
	cfg.APIKeys = []string{"openai-key"}
	cfg.TypeSafe = moderationEngineDefaults(ContentModerationEngineTypeSafe)
	cfg.TypeSafe.APIKeys = []string{"typesafe-key"}
	cfg.TypeSafe.BaseURL = server.URL
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo.values[SettingKeyContentModerationConfig] = string(raw)
	s := &ContentModerationService{settingRepo: repo, httpClient: server.Client()}
	thresholds := map[string]float64{"sexual": 0.3}
	result, err := s.TestAPIKeys(context.Background(), TestContentModerationAPIKeysInput{Engine: ContentModerationEngineTypeSafe, Prompt: "test", Thresholds: &thresholds})
	require.NoError(t, err)
	require.True(t, result.AuditResult.Flagged)
	require.Equal(t, "jev-test", result.AuditResult.EngineMeta.Model)
	require.Equal(t, string(raw), repo.values[SettingKeyContentModerationConfig])
}

func TestContentModerationEngineRuntimeSwitchKeepsInFlightSnapshot(t *testing.T) {
	cfg := defaultContentModerationConfig()
	cfg.APIKeys = []string{"openai-key"}
	cfg.TypeSafe = moderationEngineDefaults(ContentModerationEngineTypeSafe)
	cfg.TypeSafe.APIKeys = []string{"typesafe-key"}
	cfg.TypeSafe.Thresholds["sexual"] = 0.91
	raw, err := json.Marshal(cfg)
	require.NoError(t, err)
	repo := &contentModerationRuntimeSettingRepo{values: map[string]string{
		SettingKeyRiskControlEnabled:      "true",
		SettingKeyContentModerationConfig: string(raw),
	}}
	s := runtimeCacheTestService(repo, time.Hour)
	old, err := s.loadRuntimeSnapshot(context.Background())
	require.NoError(t, err)
	engine := ContentModerationEngineTypeSafe
	_, err = s.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{Engine: &engine})
	require.NoError(t, err)
	current, err := s.loadRuntimeSnapshot(context.Background())
	require.NoError(t, err)
	require.Equal(t, ContentModerationEngineTypeSafe, current.config.Engine)
	require.Equal(t, []string{"typesafe-key"}, current.config.apiKeys())
	require.Equal(t, 0.91, current.config.Thresholds["sexual"])
	require.Equal(t, ContentModerationEngineOpenAI, old.config.Engine)
	require.Equal(t, []string{"openai-key"}, old.config.apiKeys())
	status, err := s.GetStatus(context.Background())
	require.NoError(t, err)
	require.Equal(t, ContentModerationEngineTypeSafe, status.Engine)
	require.Equal(t, scopedModerationKeyHash("typesafe-key", ContentModerationEngineTypeSafe), status.APIKeyStatuses[0].KeyHash)
}

func TestContentModerationOpenAIEngineMetaRecordedOnSuccessAndError(t *testing.T) {
	t.Run("success records model and engine", func(t *testing.T) {
		client := newContentModerationTestHTTPClient(t, http.StatusOK, `{"model":"omni-moderation-2024-09-26","results":[{"flagged":true,"category_scores":{"sexual":0.99}}]}`, nil)
		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.Mode = ContentModerationModePreBlock
		cfg.BaseURL = contentModerationTestBaseURL
		cfg.APIKeys = []string{"sk-test-1"}
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)

		repo := &contentModerationTestRepo{}
		svc := NewContentModerationServiceWithHTTPClient(
			&contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled:      "true",
				SettingKeyContentModerationConfig: string(rawCfg),
			}},
			repo, &contentModerationTestHashCache{}, nil, nil, nil, nil, nil, client,
		)
		decision, err := svc.Check(context.Background(), ContentModerationCheckInput{
			RequestID: "req-ok",
			Endpoint:  "/v1/chat/completions",
			Provider:  "openai",
			Protocol:  "openai_chat",
			Body:      []byte(`{"messages":[{"role":"user","content":"test content"}]}`),
		})
		require.NoError(t, err)
		require.True(t, decision.Blocked)
		require.Len(t, repo.logs, 1)
		require.NotNil(t, repo.logs[0].EngineMeta)
		require.Equal(t, ContentModerationEngineOpenAI, repo.logs[0].EngineMeta.Engine)
		require.Equal(t, "omni-moderation-2024-09-26", repo.logs[0].EngineMeta.Model)
	})

	t.Run("error records attempt engine meta with empty model", func(t *testing.T) {
		client := newContentModerationTestHTTPClient(t, http.StatusInternalServerError, `{"error":"upstream down"}`, nil)
		cfg := defaultContentModerationConfig()
		cfg.Enabled = true
		cfg.Mode = ContentModerationModePreBlock
		cfg.RecordNonHits = true
		cfg.RetryCount = 0
		cfg.BaseURL = contentModerationTestBaseURL
		cfg.APIKeys = []string{"sk-test-1"}
		rawCfg, err := json.Marshal(cfg)
		require.NoError(t, err)

		repo := &contentModerationTestRepo{}
		svc := NewContentModerationServiceWithHTTPClient(
			&contentModerationTestSettingRepo{values: map[string]string{
				SettingKeyRiskControlEnabled:      "true",
				SettingKeyContentModerationConfig: string(rawCfg),
			}},
			repo, &contentModerationTestHashCache{}, nil, nil, nil, nil, nil, client,
		)
		decision, err := svc.Check(context.Background(), ContentModerationCheckInput{
			RequestID: "req-err",
			Endpoint:  "/v1/chat/completions",
			Provider:  "openai",
			Protocol:  "openai_chat",
			Body:      []byte(`{"messages":[{"role":"user","content":"test content"}]}`),
		})
		require.NoError(t, err)
		require.False(t, decision.Blocked)
		require.Len(t, repo.logs, 1)
		require.Equal(t, ContentModerationActionError, repo.logs[0].Action)
		require.NotNil(t, repo.logs[0].EngineMeta)
		require.Equal(t, ContentModerationEngineOpenAI, repo.logs[0].EngineMeta.Engine)
		require.Empty(t, repo.logs[0].EngineMeta.Model)
	})
}

func TestContentModerationTestAPIKeys_ThresholdsOverrideAndEngineMeta(t *testing.T) {
	client := newContentModerationTestHTTPClient(t, http.StatusOK, `{"model":"omni-moderation-latest","results":[{"flagged":false,"category_scores":{"sexual":0.42}}]}`, nil)
	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyContentModerationConfig: `{"enabled":true,"mode":"pre_block","base_url":"http://moderation.invalid","api_keys":["sk-test-1"]}`,
	}}
	svc := NewContentModerationServiceWithHTTPClient(settingRepo, nil, nil, nil, nil, nil, nil, nil, client)

	override := map[string]float64{"sexual": 0.30}
	res, err := svc.TestAPIKeys(context.Background(), TestContentModerationAPIKeysInput{
		Engine:     ContentModerationEngineOpenAI,
		Thresholds: &override,
		Prompt:     "hello",
	})
	require.NoError(t, err)
	require.NotNil(t, res.AuditResult)
	require.True(t, res.AuditResult.Flagged)
	require.NotNil(t, res.AuditResult.EngineMeta)
	require.Equal(t, ContentModerationEngineOpenAI, res.AuditResult.EngineMeta.Engine)
	require.Equal(t, "omni-moderation-latest", res.AuditResult.EngineMeta.Model)

	// Saved threshold remains default (0.65).
	view, err := svc.GetConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, 0.65, view.Thresholds["sexual"])
}
