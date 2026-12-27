package handler

import (
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/gemini"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// filterModelsByCustomList returns the custom selection that is also in the
// final visible catalog, keeping the selection order and dropping duplicates.
// A nil availableModels means no account-level catalog exists, so fallbackModels
// is the source. A non-nil empty availableModels (for example, every OpenAI
// model retired) yields an empty result and never falls back.
func filterModelsByCustomList(availableModels, fallbackModels, selectedModels []string) []string {
	source := availableModels
	if availableModels == nil {
		source = fallbackModels
	}

	allowed := make([]string, 0, len(source))
	for _, model := range source {
		model = strings.TrimSpace(model)
		if model != "" {
			allowed = append(allowed, model)
		}
	}

	seen := make(map[string]struct{}, len(selectedModels))
	filtered := make([]string, 0, len(selectedModels))
	for _, model := range selectedModels {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		if !customModelsListAllowsModel(allowed, model) {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		seen[model] = struct{}{}
		filtered = append(filtered, model)
	}
	return filtered
}

func customModelsListAllowsModel(availablePatterns []string, model string) bool {
	for _, pattern := range availablePatterns {
		if pattern == model {
			return true
		}
		if strings.HasSuffix(pattern, "*") && strings.HasPrefix(model, strings.TrimSuffix(pattern, "*")) {
			return true
		}
	}
	return false
}

// defaultModelIDsForPlatform lists the platform's built-in model IDs. It is the
// fallback source when an account-level catalog is absent.
func defaultModelIDsForPlatform(platform string) []string {
	switch platform {
	case service.PlatformOpenAI:
		return openai.DefaultModelIDs()
	case service.PlatformGemini:
		ids := make([]string, 0, len(geminicli.DefaultModels))
		for _, model := range geminicli.DefaultModels {
			ids = append(ids, model.ID)
		}
		return ids
	case service.PlatformAntigravity:
		models := antigravity.DefaultModels()
		ids := make([]string, 0, len(models))
		for _, model := range models {
			ids = append(ids, model.ID)
		}
		return ids
	case service.PlatformGrok:
		return xai.DefaultModelIDs()
	case service.PlatformTypeSafe:
		return []string{typesafe.JevLatestModel}
	case service.PlatformAnthropic:
		ids := make([]string, 0, len(claude.DefaultModels))
		for _, model := range claude.DefaultModels {
			ids = append(ids, model.ID)
		}
		return ids
	default:
		return nil
	}
}

func claudeModelsFromIDs(ids []string) []claude.Model {
	models := make([]claude.Model, 0, len(ids))
	for _, id := range ids {
		models = append(models, claude.Model{
			ID:          id,
			Type:        "model",
			DisplayName: id,
			CreatedAt:   "2024-01-01T00:00:00Z",
		})
	}
	return models
}

// geminiCustomModelsList builds the Gemini native list from the custom selection.
// Built-in Gemini models supply their metadata. An ID outside that catalog
// gets a minimal models/<id> entry, as long as it passes the group's
// visibility rule. The result keeps the selection order.
func geminiCustomModelsList(selected []string, visibility geminiModelVisibility) gemini.ModelsListResponse {
	catalog := gemini.DefaultModels()
	byID := make(map[string]gemini.Model, len(catalog))
	for _, model := range catalog {
		byID[strings.TrimPrefix(model.Name, "models/")] = model
	}

	seen := make(map[string]struct{}, len(selected))
	models := make([]gemini.Model, 0, len(selected))
	for _, id := range selected {
		id = strings.TrimPrefix(strings.TrimSpace(id), "models/")
		if id == "" || !visibility.allows(id) {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		model, ok := byID[id]
		if !ok {
			model = gemini.FallbackModel(id)
		}
		seen[id] = struct{}{}
		models = append(models, model)
	}
	return gemini.ModelsListResponse{Models: models}
}
