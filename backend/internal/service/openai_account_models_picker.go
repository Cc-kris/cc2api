package service

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
)

const openAIAccountModelsCacheTTL = 5 * time.Minute

// openAIAccountModelsCacheKey identifies the raw discovery dimensions of an
// account. Model mapping is deliberately absent: mapping changes must reuse the
// raw catalog and only re-run the projection.
type openAIAccountModelsCacheKey struct {
	accountID   int64
	accountType string
	baseURL     string
}

type openAIAccountModelsCacheEntry struct {
	body      []byte
	fetchedAt time.Time
}

// openAIAccountModelsRawCatalog returns the raw standard OpenAI /v1/models body
// for the account, memoized per account dimension for a short TTL.
func (s *AccountTestService) openAIAccountModelsRawCatalog(ctx context.Context, account *Account) ([]byte, error) {
	if s == nil || account == nil {
		return nil, errors.New("OpenAI account is required")
	}
	key := openAIAccountModelsCacheKey{
		accountID:   account.ID,
		accountType: account.Type,
		baseURL:     strings.TrimSpace(account.GetOpenAIBaseURL()),
	}
	now := time.Now()
	s.openAIModelsCacheMu.Lock()
	if entry, ok := s.openAIModelsCache[key]; ok && now.Sub(entry.fetchedAt) < openAIAccountModelsCacheTTL {
		body := append([]byte(nil), entry.body...)
		s.openAIModelsCacheMu.Unlock()
		return body, nil
	}
	s.openAIModelsCacheMu.Unlock()

	rawBody, err := s.fetchOpenAIAccountModelsRaw(ctx, account)
	if err != nil {
		return nil, err
	}
	s.openAIModelsCacheMu.Lock()
	if s.openAIModelsCache == nil {
		s.openAIModelsCache = make(map[openAIAccountModelsCacheKey]openAIAccountModelsCacheEntry)
	}
	s.openAIModelsCache[key] = openAIAccountModelsCacheEntry{
		body:      append([]byte(nil), rawBody...),
		fetchedAt: now,
	}
	s.openAIModelsCacheMu.Unlock()
	return rawBody, nil
}

// fetchOpenAIAccountModelsRaw discovers the raw catalog. OAuth accounts reuse
// the authenticated Codex manifest; API key accounts use the regular upstream
// /v1/models endpoint through the shared account-test transport.
func (s *AccountTestService) fetchOpenAIAccountModelsRaw(ctx context.Context, account *Account) ([]byte, error) {
	if account.IsOpenAIOAuth() {
		manifest, err := s.openaiGatewayService.fetchCodexModelsManifest(ctx, account, "", "", s.openAIModelsOAuthClient)
		if err != nil {
			return nil, err
		}
		if manifest == nil || manifest.NotModified || len(manifest.Body) == 0 {
			return nil, errors.New("OpenAI Codex models manifest is empty")
		}
		return openAIAccountModelsBodyFromCodexManifest(manifest.Body)
	}

	modelIDs, body, _, err := s.fetchUpstreamModelList(ctx, account)
	// An upstream body makes even an empty catalog authoritative; config and
	// transport failures carry no body and must surface as errors.
	if len(body) > 0 {
		if normalized, normalizeErr := normalizeOpenAIAccountModelsBody(body); normalizeErr == nil {
			return normalized, nil
		}
	}
	if err != nil {
		return nil, err
	}
	return openAIAccountModelsBodyFromIDs(modelIDs), nil
}

// openAIAccountModelsBodyFromCodexManifest reshapes the Codex manifest
// ({"models":[{"slug":...}]}) onto the standard OpenAI listing shape. Only the
// fields the picker needs are kept; the manifest's client-only fields must not
// leak into the catalog.
func openAIAccountModelsBodyFromCodexManifest(body []byte) ([]byte, error) {
	_, entries, err := modelCatalogEntries(body, "models")
	if err != nil {
		return nil, err
	}
	data := make([]json.RawMessage, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, raw := range entries {
		var entry struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
		}
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		id := strings.TrimSpace(entry.Slug)
		if id == "" || strings.Contains(id, "*") {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		item := map[string]any{
			"id":       id,
			"object":   "model",
			"type":     "model",
			"created":  int64(0),
			"owned_by": "openai",
		}
		if name := strings.TrimSpace(entry.DisplayName); name != "" {
			item["display_name"] = name
		}
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		data = append(data, encoded)
	}
	return json.Marshal(struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}{Object: "list", Data: data})
}

// normalizeOpenAIAccountModelsBody copies a standard upstream listing into the
// canonical picker shape without mutating the upstream body.
func normalizeOpenAIAccountModelsBody(body []byte) ([]byte, error) {
	envelope, entries, err := modelCatalogEntries(body, "data")
	if err != nil {
		return nil, err
	}
	data := make([]json.RawMessage, 0, len(entries))
	seen := make(map[string]struct{}, len(entries))
	for _, raw := range entries {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entry); err != nil || entry == nil {
			continue
		}
		var id string
		if err := json.Unmarshal(entry["id"], &id); err != nil {
			continue
		}
		id = strings.TrimSpace(id)
		if id == "" || strings.Contains(id, "*") {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		entry["id"], _ = json.Marshal(id)
		if len(entry["object"]) == 0 || string(entry["object"]) == "null" {
			entry["object"] = json.RawMessage(`"model"`)
		}
		if len(entry["created"]) == 0 || string(entry["created"]) == "null" {
			entry["created"] = json.RawMessage(`0`)
		}
		if len(entry["owned_by"]) == 0 || string(entry["owned_by"]) == "null" {
			entry["owned_by"] = json.RawMessage(`"openai"`)
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		data = append(data, encoded)
	}
	envelope["data"], _ = json.Marshal(data)
	return json.Marshal(envelope)
}

func openAIAccountModelsBodyFromIDs(modelIDs []string) []byte {
	data := make([]json.RawMessage, 0, len(modelIDs))
	seen := make(map[string]struct{}, len(modelIDs))
	for _, rawID := range modelIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || strings.Contains(id, "*") {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		encoded, _ := json.Marshal(map[string]any{
			"id":       id,
			"object":   "model",
			"type":     "model",
			"created":  int64(0),
			"owned_by": "openai",
		})
		data = append(data, encoded)
	}
	body, _ := json.Marshal(struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}{Object: "list", Data: data})
	return body
}

// projectOpenAIAccountModelEntries applies the account model mapping to a copy
// of the raw catalog. Passthrough (or no mapping) returns the raw body
// untouched. Otherwise a public name is kept only when the mapping resolves and
// its target exists in the raw catalog; aliases are relabelled with the public
// ID, mirroring gateway projection.
func projectOpenAIAccountModelEntries(rawBody []byte, account *Account) ([]byte, error) {
	if account.IsOpenAIPassthroughEnabled() || len(account.GetModelMapping()) == 0 {
		return append([]byte(nil), rawBody...), nil
	}
	envelope, entries, err := modelCatalogEntries(rawBody, "data")
	if err != nil {
		return nil, err
	}
	byID := make(map[string]json.RawMessage, len(entries))
	candidates := make([]string, 0, len(entries))
	for _, raw := range entries {
		var entry struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(raw, &entry) != nil {
			continue
		}
		id := strings.TrimSpace(entry.ID)
		if id == "" || strings.Contains(id, "*") {
			continue
		}
		if _, ok := byID[id]; !ok {
			byID[id] = raw
			candidates = append(candidates, id)
		}
	}
	aliases := make([]string, 0, len(account.GetModelMapping()))
	for alias := range account.GetModelMapping() {
		aliases = append(aliases, alias)
	}
	sort.Strings(aliases)
	candidates = append(candidates, aliases...)

	projected := make([]json.RawMessage, 0, len(candidates))
	seen := make(map[string]struct{}, len(candidates))
	for _, id := range candidates {
		id = strings.TrimSpace(id)
		if id == "" || strings.Contains(id, "*") {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		target, matched := account.ResolveMappedModel(id)
		raw, available := byID[strings.TrimSpace(target)]
		if !matched || !available {
			continue
		}
		seen[id] = struct{}{}
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entry); err != nil {
			return nil, err
		}
		entry["id"], _ = json.Marshal(id)
		if id != target {
			entry["display_name"], _ = json.Marshal(id)
		}
		encoded, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		projected = append(projected, encoded)
	}
	envelope["data"], err = json.Marshal(projected)
	if err != nil {
		return nil, err
	}
	return json.Marshal(envelope)
}

// appendOAuthOpenAIImageModels adds locally supported GPT image models to the
// OAuth picker because Codex discovery lists Responses drivers only. An alias
// is added only when its target is a real image model; passthrough keeps native
// image names and ignores mapping targets.
func appendOAuthOpenAIImageModels(account *Account, models *[]openai.Model) {
	passthrough := account.IsOpenAIPassthroughEnabled()
	seen := make(map[string]bool, len(*models))
	for _, model := range *models {
		seen[model.ID] = true
	}
	for _, model := range openai.DefaultModels {
		if !IsGPTImageGenerationModel(model.ID) || !account.IsModelSupported(model.ID) || seen[model.ID] {
			continue
		}
		if !passthrough && !IsGPTImageGenerationModel(account.GetMappedModel(model.ID)) {
			continue
		}
		*models = append(*models, model)
		seen[model.ID] = true
	}
	for publicID := range account.GetModelMapping() {
		if strings.Contains(publicID, "*") || seen[publicID] {
			continue
		}
		target := publicID
		if !passthrough {
			target = account.GetMappedModel(publicID)
		}
		if !IsGPTImageGenerationModel(target) {
			continue
		}
		*models = append(*models, openai.Model{
			ID:          publicID,
			Object:      "model",
			Type:        "model",
			OwnedBy:     "openai",
			DisplayName: openaiCodexDisplayName(publicID),
		})
		seen[publicID] = true
	}
}
