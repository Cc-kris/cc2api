package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestContentModerationEngineProfilesPreserveLegacyAndModelFilter(t *testing.T) {
	settingRepo := &contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyContentModerationConfig: `{"enabled":true,"mode":"pre_block","base_url":"http://moderation.invalid","model":"omni-moderation-latest","api_key":"sk-legacy-1234","model_filter":{"type":"include","models":["gpt-5.4"]}}`,
	}}
	svc := NewContentModerationService(settingRepo, nil, nil, nil, nil, nil, nil, nil)

	view, err := svc.GetConfig(context.Background())
	require.NoError(t, err)
	require.Equal(t, ContentModerationEngineOpenAI, view.Engine)
	require.Equal(t, ContentModerationModelFilterInclude, view.ModelFilter.Type)
	require.Equal(t, []string{"gpt-5.4"}, view.ModelFilter.Models)
	require.Contains(t, view.EngineConfigs, ContentModerationEngineOpenAI)
	require.NotContains(t, view.EngineConfigs, "typesafe")
	require.True(t, view.EngineConfigs[ContentModerationEngineOpenAI].APIKeyConfigured)
	require.Equal(t, []string{"********1234"}, view.EngineConfigs[ContentModerationEngineOpenAI].APIKeyMasks)

	// Updating via engine_configs preserves ModelFilter and masks API keys.
	newModel := "omni-moderation-2024-09-26"
	newKey := "sk-added-9999"
	updated, err := svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{
		EngineConfigs: map[string]UpdateContentModerationEngineInput{
			ContentModerationEngineOpenAI: {
				Model:  &newModel,
				APIKey: &newKey,
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, ContentModerationEngineOpenAI, updated.Engine)
	require.Equal(t, newModel, updated.Model)
	require.Equal(t, 2, updated.APIKeyCount)
	require.Equal(t, ContentModerationModelFilterInclude, updated.ModelFilter.Type)
	require.Equal(t, []string{"gpt-5.4"}, updated.ModelFilter.Models)
	rawView, err := json.Marshal(updated)
	require.NoError(t, err)
	require.NotContains(t, string(rawView), "sk-legacy-1234")
	require.NotContains(t, string(rawView), "sk-added-9999")
}

func TestContentModerationRejectsTypeSafeAndUnknownEngine(t *testing.T) {
	svc := NewContentModerationService(&contentModerationTestSettingRepo{values: map[string]string{}}, nil, nil, nil, nil, nil, nil, nil)

	for _, invalid := range []string{"typesafe", "custom_engine"} {
		eng := invalid
		_, err := svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{
			Engine: &eng,
		})
		require.Error(t, err, "UpdateConfig should reject engine=%q", invalid)

		_, err = svc.UpdateConfig(context.Background(), UpdateContentModerationConfigInput{
			EngineConfigs: map[string]UpdateContentModerationEngineInput{
				invalid: {},
			},
		})
		require.Error(t, err, "UpdateConfig engine_configs should reject engine=%q", invalid)

		_, err = svc.TestAPIKeys(context.Background(), TestContentModerationAPIKeysInput{
			Engine: invalid,
		})
		require.Error(t, err, "TestAPIKeys should reject engine=%q", invalid)
	}

	// Stored config with unsupported engine is also rejected.
	badSvc := NewContentModerationService(&contentModerationTestSettingRepo{values: map[string]string{
		SettingKeyContentModerationConfig: `{"engine":"typesafe"}`,
	}}, nil, nil, nil, nil, nil, nil, nil)
	_, err := badSvc.GetConfig(context.Background())
	require.Error(t, err)
}

func TestContentModerationEngineThresholdDefaultsAreIndependent(t *testing.T) {
	first := moderationEngineDefaults(ContentModerationEngineOpenAI)
	second := moderationEngineDefaults(ContentModerationEngineOpenAI)
	first.Thresholds["sexual"] = 0.12
	require.NotEqual(t, first.Thresholds["sexual"], second.Thresholds["sexual"])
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
