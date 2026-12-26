package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
)

// UpstreamModelSyncErrorKind classifies model sync failures for safe HTTP mapping.
type UpstreamModelSyncErrorKind string

const (
	// UpstreamModelSyncErrorConfiguration means the account or server configuration cannot perform the sync.
	UpstreamModelSyncErrorConfiguration UpstreamModelSyncErrorKind = "configuration"
	// UpstreamModelSyncErrorUnsupported means the account format is intentionally unsupported for live model sync.
	UpstreamModelSyncErrorUnsupported UpstreamModelSyncErrorKind = "unsupported"
	// UpstreamModelSyncErrorUpstream means the configured upstream failed or returned an unusable response.
	UpstreamModelSyncErrorUpstream UpstreamModelSyncErrorKind = "upstream"
	UpstreamModelSyncErrorInternal UpstreamModelSyncErrorKind = "internal"
)

// UpstreamModelSyncError keeps internal failure details wrapped while exposing a safe client message.
type UpstreamModelSyncError struct {
	Kind       UpstreamModelSyncErrorKind
	Message    string
	Err        error
	StatusCode int
}

func (e *UpstreamModelSyncError) Error() string {
	if e == nil {
		return ""
	}
	// Transport and parser errors may contain request URLs or reflected data.
	// Keep the cause available to errors.Is/As, not to logs or clients.
	return e.SafeMessage()
}

func (e *UpstreamModelSyncError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// SafeMessage returns the sanitized message that can be sent to API clients.
func (e *UpstreamModelSyncError) SafeMessage() string {
	if e == nil || strings.TrimSpace(e.Message) == "" {
		return "Failed to sync upstream models"
	}
	message := strings.TrimSpace(logredact.RedactText(e.Message))
	if len(message) > 256 {
		message = message[:256] + "..."
	}
	if message == "" {
		return "Failed to sync upstream models"
	}
	return message
}

func newUpstreamModelSyncConfigError(message string, err error) error {
	return &UpstreamModelSyncError{Kind: UpstreamModelSyncErrorConfiguration, Message: message, Err: err}
}

func newUpstreamModelSyncUnsupportedError(message string, err error) error {
	return &UpstreamModelSyncError{Kind: UpstreamModelSyncErrorUnsupported, Message: message, Err: err}
}

func newUpstreamModelSyncUpstreamError(message string, err error) error {
	return &UpstreamModelSyncError{Kind: UpstreamModelSyncErrorUpstream, Message: message, Err: err}
}

// UpstreamModelCatalog preserves the existing models DTO with Grok-only provenance.
// Metadata carries the capability metadata retained or discovered by this sync;
// it is computed in-memory because the fork has no models.dev enrichment layer.
type UpstreamModelCatalog struct {
	Models               []string                         `json:"models"`
	Metadata             map[string]UpstreamModelMetadata `json:"metadata,omitempty"`
	DiscoverySource      string                           `json:"discovery_source,omitempty"`
	Warnings             []UpstreamModelSyncWarning       `json:"warnings,omitempty"`
	GrokModelDiagnostics *GrokModelDiagnostics            `json:"grok_model_diagnostics,omitempty"`
}

const upstreamModelCatalogConfiguredFallbackCode = "upstream_model_catalog_configured_fallback"

type UpstreamModelSyncWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// FetchUpstreamSupportedModels is the read-only preview; it never writes a catalog.
func (s *AccountTestService) FetchUpstreamSupportedModels(ctx context.Context, account *Account) ([]string, error) {
	models, _, _, err := s.fetchUpstreamModelList(ctx, account)
	return models, err
}

// SyncUpstreamModelCatalog reuses preview's request/parser and records genuine
// observations for saved Grok accounts only. A fallback never attests to listing.
func (s *AccountTestService) SyncUpstreamModelCatalog(ctx context.Context, account *Account) (*UpstreamModelCatalog, error) {
	started := time.Now().UTC()
	models, body, req, err := s.fetchUpstreamModelList(ctx, account)
	liveListAvailable := err == nil
	catalog := &UpstreamModelCatalog{Models: models}
	if s == nil || account == nil || !account.IsGrok() {
		return syncNonGrokUpstreamModelCatalog(account, catalog, body, liveListAvailable, err)
	}
	if err == nil {
		catalog.DiscoverySource = "upstream"
	}
	observation := buildGrokCatalogObservation(account, req, started, models, err)
	var syncErr *UpstreamModelSyncError
	if err != nil && errors.As(err, &syncErr) && (syncErr.StatusCode == http.StatusNotFound || syncErr.StatusCode == http.StatusMethodNotAllowed) {
		if configured := grokConfiguredCatalogModels(account); len(configured) != 0 {
			observation.Attempt.Status = grokCatalogStatusConfiguredFallback
			catalog.Models, catalog.DiscoverySource = configured, "configured_fallback"
			catalog.Warnings = []UpstreamModelSyncWarning{{Code: "grok_model_catalog_configured_fallback", Message: "Upstream model listing is unavailable; these are configured model IDs, not an upstream observation."}}
			err = nil
		}
	}
	if account.ID > 0 {
		if _, saveErr := PersistGrokCatalogObservation(ctx, s.accountRepo, account.ID, observation); saveErr != nil {
			if err == nil {
				return nil, &UpstreamModelSyncError{Kind: UpstreamModelSyncErrorInternal, Message: "Failed to save upstream model catalog", Err: saveErr}
			}
			slog.Warn("grok_model_catalog_attempt_not_saved", "account_id", account.ID)
		}
	}
	if err != nil {
		return nil, err
	}
	return catalog, nil
}

// syncNonGrokUpstreamModelCatalog adapts the upstream capability-retention
// contract to the fork, which has no models.dev enrichment or snapshot write
// path. Configured model IDs stand in when the endpoint is unsupported, and the
// retained capability metadata is exposed on the returned catalog.
func syncNonGrokUpstreamModelCatalog(account *Account, catalog *UpstreamModelCatalog, body []byte, liveListAvailable bool, err error) (*UpstreamModelCatalog, error) {
	if err != nil {
		if upstreamModelListEndpointUnsupported(err) {
			if configured := configuredUpstreamModelsForCapabilitySync(account); len(configured) > 0 {
				catalog.Models = configured
				catalog.DiscoverySource = "configured_fallback"
				catalog.Warnings = append(catalog.Warnings, UpstreamModelSyncWarning{
					Code:    upstreamModelCatalogConfiguredFallbackCode,
					Message: "Upstream model listing is unavailable; these are configured model IDs, not an upstream observation.",
				})
				catalog.Metadata = upstreamModelMetadataAfterSync(account, configured, nil, false)
				return catalog, nil
			}
		}
		// A transport/5xx failure is not evidence of removal: keep the previous
		// metadata on the returned catalog instead of yielding an empty result.
		catalog.Metadata = upstreamModelMetadataAfterSync(account, catalog.Models, nil, false)
		return catalog, err
	}
	catalog.Metadata = upstreamModelMetadataAfterSync(account, catalog.Models, body, liveListAvailable)
	return catalog, nil
}

// upstreamModelMetadataAfterSync resolves the capability metadata that survives
// a sync. A live listing restricts retention to the current capability IDs (the
// live models plus explicit model_mapping targets); an unavailable listing keeps
// every known entry because it cannot prove an explicit removal. Live metadata
// wins over the previous snapshot so newly advertised models are added.
func upstreamModelMetadataAfterSync(account *Account, models []string, body []byte, liveListAvailable bool) map[string]UpstreamModelMetadata {
	if account == nil {
		return nil
	}
	var live map[string]UpstreamModelMetadata
	if liveListAvailable && len(body) > 0 {
		live = extractUpstreamModelMetadata(body, account.IsGrok())
	}
	capabilityIDs := dedupeAndSortModelIDs(append(append([]string{}, models...), configuredUpstreamModelsForCapabilitySync(account)...))
	return retainedUpstreamModelMetadata(account.GetUpstreamModelMetadataSnapshot(), live, capabilityIDs, liveListAvailable)
}

func retainedUpstreamModelMetadata(previous *UpstreamModelMetadataSnapshot, live map[string]UpstreamModelMetadata, capabilityIDs []string, liveListAvailable bool) map[string]UpstreamModelMetadata {
	capabilitySet := make(map[string]struct{}, len(capabilityIDs))
	for _, modelID := range capabilityIDs {
		capabilitySet[strings.TrimSpace(modelID)] = struct{}{}
	}
	retained := make(map[string]UpstreamModelMetadata)
	if previous != nil {
		for modelID, metadata := range previous.Models {
			if _, ok := capabilitySet[strings.TrimSpace(modelID)]; liveListAvailable && !ok {
				continue
			}
			retained[modelID] = metadata
		}
	}
	for modelID, metadata := range live {
		if _, ok := capabilitySet[strings.TrimSpace(modelID)]; liveListAvailable && !ok {
			continue
		}
		retained[modelID] = metadata
	}
	if len(retained) == 0 {
		return nil
	}
	return retained
}

func upstreamModelListEndpointUnsupported(err error) bool {
	var syncErr *UpstreamModelSyncError
	if !errors.As(err, &syncErr) {
		return false
	}
	return syncErr.StatusCode == http.StatusNotFound || syncErr.StatusCode == http.StatusMethodNotAllowed
}

func grokConfiguredCatalogModels(account *Account) []string {
	// Do not turn built-in mapping defaults into configured fallback models.
	mapping, _ := account.Credentials["model_mapping"].(map[string]any)
	opts := xai.RuntimeModelMappingOptions()
	models := make([]string, 0, len(mapping))
	for _, raw := range mapping {
		id, ok := raw.(string)
		if !ok || strings.Contains(id, "*") {
			continue
		}
		id = xai.ResolveGrokTextResponsesModelID(id, opts.DefaultText)
		if grokCatalogSafeID(account, id) {
			models = append(models, id)
		}
	}
	return dedupeAndSortModelIDs(models)
}

// fetchUpstreamModelList returns the live model IDs together with the raw
// response body so callers can also recover capability metadata.
func (s *AccountTestService) fetchUpstreamModelList(ctx context.Context, account *Account) ([]string, []byte, *http.Request, error) {
	if s == nil {
		return nil, nil, nil, newUpstreamModelSyncConfigError("Account test service is not configured", nil)
	}
	if account == nil {
		return nil, nil, nil, newUpstreamModelSyncConfigError("Account is required", nil)
	}
	if account.Platform == PlatformAntigravity && account.Type != AccountTypeAPIKey {
		models, err := s.fetchAntigravityOAuthUpstreamModels(ctx, account)
		return models, nil, nil, err
	}
	if s.httpUpstream == nil {
		return nil, nil, nil, newUpstreamModelSyncConfigError("Upstream HTTP client is not configured", nil)
	}
	if account.IsGemini() && account.IsVertexServiceAccount() {
		models, err := s.fetchVertexGeminiUpstreamModels(ctx, account)
		return models, nil, nil, err
	}
	req, err := s.buildUpstreamModelsRequest(ctx, account)
	if err != nil {
		return nil, nil, nil, err
	}
	resp, err := s.doUpstreamModelsRequest(req, upstreamModelsProxyURL(account), account)
	if err != nil {
		return nil, nil, req, newUpstreamModelSyncUpstreamError("Failed to request upstream model list", err)
	}
	return readUpstreamModelList(account, req, resp, resolveModelsListReadLimit(s.cfg))
}

// readUpstreamModelList owns the response body. Preview shares parsing with
// saved sync, but uses a pinned transport and an independent hard limit.
func readUpstreamModelList(account *Account, req *http.Request, resp *http.Response, bodyLimit int64) ([]string, []byte, *http.Request, error) {
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices ||
		(account.IsGrok() && resp.StatusCode != http.StatusOK) {
		return nil, nil, req, &UpstreamModelSyncError{Kind: UpstreamModelSyncErrorUpstream, Message: fmt.Sprintf("Upstream model list request failed with HTTP %d", resp.StatusCode), StatusCode: resp.StatusCode}
	}
	body, err := readUpstreamResponseBodyLimited(resp.Body, bodyLimit)
	if errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
		return nil, nil, req, newUpstreamModelSyncUpstreamError("Upstream model list response is too large", fmt.Errorf("response exceeds %d bytes: %w", bodyLimit, err))
	}
	if err != nil {
		return nil, nil, req, newUpstreamModelSyncUpstreamError("Failed to read upstream model list", err)
	}
	extract := extractUpstreamModelIDs
	if account.IsGrok() {
		extract = extractGrokUpstreamModelIDs
	}
	models, err := extract(body)
	if err != nil && !errors.Is(err, errGrokCatalogEmpty) {
		return nil, body, req, newUpstreamModelSyncUpstreamError("Upstream model list response was not valid JSON", err)
	}
	if account.IsGrok() {
		// Even a successful upstream can reflect the actual request's credentials.
		models = filteredGrokCatalogIDs(account, models, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	}
	if len(models) == 0 {
		return nil, body, req, newUpstreamModelSyncUpstreamError("Upstream returned no supported models", errGrokCatalogEmpty)
	}
	return models, body, req, nil
}

func (s *AccountTestService) buildUpstreamModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	switch {
	case account.Platform == PlatformAntigravity:
		return s.buildAntigravityAPIKeyModelsRequest(ctx, account)
	case account.IsGrok():
		return s.buildGrokUpstreamModelsRequest(ctx, account)
	case account.IsOpenAI():
		return s.buildOpenAIUpstreamModelsRequest(ctx, account)
	case account.IsGemini():
		return s.buildGeminiUpstreamModelsRequest(ctx, account)
	case account.IsAnthropic():
		return s.buildAnthropicUpstreamModelsRequest(ctx, account)
	default:
		return nil, newUpstreamModelSyncUnsupportedError(
			fmt.Sprintf("Unsupported platform for upstream model sync: %s", account.Platform), nil,
		)
	}
}

func (s *AccountTestService) buildGrokUpstreamModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	if account == nil {
		return nil, newUpstreamModelSyncConfigError("Account is required", nil)
	}

	switch account.Type {
	case AccountTypeAPIKey, AccountTypeOAuth:
	default:
		return nil, newUpstreamModelSyncUnsupportedError("Unsupported Grok account type for upstream model sync", nil)
	}
	// Reject invalid destinations before invoking the manual token provider,
	// which may need to refresh an existing authorized credential.
	modelsURL, err := s.grokModelDiagnosticsModelsURL(ctx, account)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Grok base URL", err)
	}
	var authToken string
	switch account.Type {
	case AccountTypeAPIKey:
		authToken = strings.TrimSpace(account.GetCredential("api_key"))
		if authToken == "" {
			return nil, newUpstreamModelSyncConfigError("No Grok API key is available", nil)
		}
	case AccountTypeOAuth:
		if s.grokTokenProvider == nil {
			return nil, newUpstreamModelSyncConfigError("Grok token provider is not configured", nil)
		}
		accessToken, err := s.grokTokenProvider.GetAccessTokenForManualTest(ctx, account)
		if err != nil {
			return nil, newUpstreamModelSyncUpstreamError("Failed to get Grok access token", err)
		}
		authToken = strings.TrimSpace(accessToken)
		if authToken == "" {
			return nil, newUpstreamModelSyncConfigError("No Grok access token is available", nil)
		}
	}

	return newGrokCatalogModelsRequest(ctx, account, modelsURL, authToken)
}

// newGrokCatalogModelsRequest builds the Grok catalog GET from a destination
// that already passed validation. The manual sync and the background refresh
// share it so header and transport rules stay identical.
func newGrokCatalogModelsRequest(ctx context.Context, account *Account, modelsURL, authToken string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, modelsURL, nil)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Grok model list URL", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+authToken)
	account.ApplyHeaderOverrides(req.Header)
	trustedCLI := account.IsGrokOAuth() && isGrokCLIProxyTarget(modelsURL)
	for key := range req.Header {
		name := strings.ToLower(key)
		if strings.HasPrefix(name, "x-grok-client-") || name == "x-xai-token-auth" ||
			name == "x-authenticateresponse" || name == "x-userid" || name == "x-email" ||
			(trustedCLI && name == "user-agent") {
			delete(req.Header, key)
		}
	}
	if trustedCLI {
		applyGrokCLIHeaders(req.Header)
		if userID := strings.TrimSpace(account.GetCredential("sub")); userID != "" {
			req.Header.Set("X-UserID", userID)
		}
		if email := strings.TrimSpace(account.GetCredential("email")); email != "" {
			req.Header.Set("X-Email", email)
		}
	}
	return req, nil
}

func (s *AccountTestService) buildAnthropicUpstreamModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	if account.IsBedrock() || account.Type == AccountTypeServiceAccount {
		return nil, newUpstreamModelSyncUnsupportedError(
			fmt.Sprintf("Unsupported Anthropic account type for upstream model sync: %s", account.Type), nil,
		)
	}

	baseURL := "https://api.anthropic.com"
	authHeaderName := ""
	authHeaderValue := ""
	betaHeader := ""

	if account.IsOAuth() {
		accessToken := strings.TrimSpace(account.GetCredential("access_token"))
		if accessToken == "" && s.claudeTokenProvider != nil {
			token, tokenErr := s.claudeTokenProvider.GetAccessToken(ctx, account)
			if tokenErr != nil {
				return nil, newUpstreamModelSyncUpstreamError("Failed to get Anthropic access token", tokenErr)
			}
			accessToken = strings.TrimSpace(token)
		}
		if accessToken == "" {
			return nil, newUpstreamModelSyncConfigError("No Anthropic access token is available", nil)
		}
		authHeaderName = "Authorization"
		authHeaderValue = "Bearer " + accessToken
		betaHeader = claude.DefaultBetaHeader
	} else if account.Type == AccountTypeAPIKey {
		apiKey := strings.TrimSpace(account.GetCredential("api_key"))
		if apiKey == "" {
			return nil, newUpstreamModelSyncConfigError("No Anthropic API key is available", nil)
		}
		baseURL = account.GetBaseURL()
		if strings.TrimSpace(baseURL) == "" {
			baseURL = "https://api.anthropic.com"
		}
		authHeaderName = "x-api-key"
		authHeaderValue = apiKey
		betaHeader = claude.APIKeyBetaHeader
	} else {
		return nil, newUpstreamModelSyncUnsupportedError(
			fmt.Sprintf("Unsupported Anthropic account type for upstream model sync: %s", account.Type), nil,
		)
	}

	normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Anthropic base URL", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildV1ModelsURL(normalizedBaseURL), nil)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Anthropic model list URL", err)
	}
	for key, value := range claude.DefaultHeaders() {
		req.Header.Set(key, value)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", betaHeader)
	req.Header.Set(authHeaderName, authHeaderValue)
	account.ApplyHeaderOverrides(req.Header)
	return req, nil
}

func (s *AccountTestService) buildAntigravityAPIKeyModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	if account.Type != AccountTypeAPIKey {
		return nil, newUpstreamModelSyncUnsupportedError(
			fmt.Sprintf("Unsupported Antigravity account type for upstream model sync: %s", account.Type), nil,
		)
	}
	apiKey := strings.TrimSpace(account.GetCredential("api_key"))
	if apiKey == "" {
		return nil, newUpstreamModelSyncConfigError("No Antigravity API key is available", nil)
	}

	baseURL := strings.TrimRight(strings.TrimSpace(account.GetCredential("base_url")), "/")
	if baseURL == "" {
		return nil, newUpstreamModelSyncConfigError("Antigravity API-key base URL is required for upstream model sync", nil)
	}
	if !strings.HasSuffix(strings.ToLower(baseURL), "/antigravity") {
		return nil, newUpstreamModelSyncUnsupportedError(
			"Antigravity API-key upstream model sync requires a compatible gateway base URL ending in /antigravity; use Antigravity OAuth for official Cloud Code upstreams",
			nil,
		)
	}
	normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Antigravity base URL", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildV1ModelsURL(normalizedBaseURL), nil)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Antigravity model list URL", err)
	}
	for key, value := range claude.DefaultHeaders() {
		req.Header.Set(key, value)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", claude.APIKeyBetaHeader)
	req.Header.Set("x-api-key", apiKey)
	return req, nil
}

func (s *AccountTestService) buildOpenAIUpstreamModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	if account.Type != AccountTypeAPIKey {
		return nil, newUpstreamModelSyncUnsupportedError(
			fmt.Sprintf("Unsupported OpenAI account type for upstream model sync: %s", account.Type), nil,
		)
	}
	apiKey := strings.TrimSpace(account.GetOpenAIApiKey())
	if apiKey == "" {
		return nil, newUpstreamModelSyncConfigError("No OpenAI API key is available", nil)
	}

	baseURL := account.GetOpenAIBaseURL()
	if strings.TrimSpace(baseURL) == "" {
		baseURL = "https://api.openai.com"
	}
	normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid OpenAI base URL", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildOpenAIModelsURL(normalizedBaseURL), nil)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid OpenAI model list URL", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	account.ApplyHeaderOverrides(req.Header)
	return req, nil
}

func (s *AccountTestService) buildGeminiUpstreamModelsRequest(ctx context.Context, account *Account) (*http.Request, error) {
	baseURL := account.GetGeminiBaseURL(geminicli.AIStudioBaseURL)
	if strings.TrimSpace(baseURL) == "" {
		baseURL = geminicli.AIStudioBaseURL
	}
	normalizedBaseURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Gemini base URL", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, buildGeminiModelsURL(normalizedBaseURL), nil)
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Invalid Gemini model list URL", err)
	}
	req.Header.Set("Accept", "application/json")

	switch account.Type {
	case AccountTypeAPIKey:
		apiKey := strings.TrimSpace(account.GetCredential("api_key"))
		if apiKey == "" {
			return nil, newUpstreamModelSyncConfigError("No Gemini API key is available", nil)
		}
		req.Header.Set("x-goog-api-key", apiKey)
	case AccountTypeOAuth:
		if strings.TrimSpace(account.GetCredential("project_id")) != "" {
			return nil, newUpstreamModelSyncUnsupportedError("Gemini Code Assist model listing is not supported by this sync button", nil)
		}
		if s.geminiTokenProvider == nil {
			return nil, newUpstreamModelSyncConfigError("Gemini token provider is not configured", nil)
		}
		accessToken, tokenErr := s.geminiTokenProvider.GetAccessToken(ctx, account)
		if tokenErr != nil {
			return nil, newUpstreamModelSyncUpstreamError("Failed to get Gemini access token", tokenErr)
		}
		accessToken = strings.TrimSpace(accessToken)
		if accessToken == "" {
			return nil, newUpstreamModelSyncConfigError("No Gemini access token is available", nil)
		}
		req.Header.Set("Authorization", "Bearer "+accessToken)
	default:
		return nil, newUpstreamModelSyncUnsupportedError(
			fmt.Sprintf("Unsupported Gemini account type for upstream model sync: %s", account.Type), nil,
		)
	}

	return req, nil
}

func (s *AccountTestService) fetchAntigravityOAuthUpstreamModels(ctx context.Context, account *Account) ([]string, error) {
	if s.antigravityGatewayService == nil || s.antigravityGatewayService.GetTokenProvider() == nil {
		return nil, newUpstreamModelSyncConfigError("Antigravity token provider is not configured", nil)
	}

	accessToken, err := s.antigravityGatewayService.GetTokenProvider().GetAccessToken(ctx, account)
	if err != nil {
		return nil, newUpstreamModelSyncUpstreamError("Failed to get Antigravity access token", err)
	}
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return nil, newUpstreamModelSyncConfigError("No Antigravity access token is available", nil)
	}

	client, err := antigravity.NewClient(upstreamModelsProxyURL(account))
	if err != nil {
		return nil, newUpstreamModelSyncConfigError("Failed to configure Antigravity client", err)
	}
	modelsResp, _, err := client.FetchAvailableModelsWithLimit(ctx, accessToken, strings.TrimSpace(account.GetCredential("project_id")), resolveModelsListReadLimit(s.cfg))
	if err != nil {
		return nil, newUpstreamModelSyncUpstreamError("Failed to fetch Antigravity available models", err)
	}
	if modelsResp == nil || len(modelsResp.Models) == 0 {
		return nil, newUpstreamModelSyncUpstreamError("Upstream returned no supported models", nil)
	}

	models := make([]string, 0, len(modelsResp.Models))
	for modelID := range modelsResp.Models {
		models = append(models, strings.TrimSpace(modelID))
	}
	return dedupeAndSortModelIDs(models), nil
}

func (s *AccountTestService) doUpstreamModelsRequest(req *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	return doUpstreamModelsTransport(s.httpUpstream, s.tlsFPProfileService, req, proxyURL, account)
}

// doUpstreamModelsTransport is the single /models transport for manual sync and
// the background Grok catalog refresh. It resolves the account TLS profile when
// a profile service is wired, and uses the account concurrency as the slot count.
func doUpstreamModelsTransport(upstream HTTPUpstream, profiles *TLSFingerprintProfileService, req *http.Request, proxyURL string, account *Account) (*http.Response, error) {
	if profiles == nil {
		return upstream.DoWithTLS(req, proxyURL, account.ID, account.Concurrency, nil)
	}
	return upstream.DoWithTLS(req, proxyURL, account.ID, account.Concurrency, profiles.ResolveTLSProfile(account))
}

func upstreamModelsProxyURL(account *Account) string {
	if account != nil && account.ProxyID != nil && account.Proxy != nil {
		return account.Proxy.URL()
	}
	return ""
}

func buildV1ModelsURL(base string) string {
	normalized := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(normalized, "/v1/models") {
		return normalized
	}
	if strings.HasSuffix(normalized, "/v1") {
		return normalized + "/models"
	}
	return normalized + "/v1/models"
}

func buildOpenAIModelsURL(base string) string {
	normalized := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(normalized, "/v1/models") {
		return normalized
	}
	if strings.HasSuffix(normalized, "/v1") {
		return normalized + "/models"
	}
	return normalized + "/v1/models"
}

func buildGeminiModelsURL(base string) string {
	normalized := strings.TrimRight(strings.TrimSpace(base), "/")
	if strings.HasSuffix(normalized, "/v1beta/models") {
		return normalized
	}
	if strings.HasSuffix(normalized, "/v1beta") {
		return normalized + "/models"
	}
	return normalized + "/v1beta/models"
}

type upstreamModelEntry struct {
	ID           string          `json:"id"`
	Model        string          `json:"model"`
	ModelID      string          `json:"modelId"`
	ModelIDSnake string          `json:"model_id"`
	Name         string          `json:"name"`
	Meta         json.RawMessage `json:"_meta"`
	Slug         string          `json:"slug"`
}

type upstreamModelEntryMetadata struct {
	ID           string `json:"id"`
	Model        string `json:"model"`
	ModelID      string `json:"modelId"`
	ModelIDSnake string `json:"model_id"`
	Name         string `json:"name"`
}

func extractUpstreamModelIDs(body []byte) ([]string, error) {
	return extractUpstreamModelIDsWithSelector(body, upstreamModelEntryID)
}

func extractGrokUpstreamModelIDs(body []byte) ([]string, error) {
	return parseGrokCatalogModelIDs(body)
}

// upstreamModelCapabilityEntry is the subset of a listing entry the fork can
// project into UpstreamModelMetadata without the upstream models.dev registry.
type upstreamModelCapabilityEntry struct {
	upstreamModelEntry
	DisplayName              string            `json:"display_name"`
	Description              string            `json:"description"`
	Reasoning                *bool             `json:"reasoning"`
	DefaultReasoningLevel    string            `json:"default_reasoning_level"`
	SupportedReasoningLevels []json.RawMessage `json:"supported_reasoning_levels"`
	InputModalities          []string          `json:"input_modalities"`
	ContextWindow            int64             `json:"context_window"`
	MaxContextWindow         int64             `json:"max_context_window"`
	MaxOutputTokens          int64             `json:"max_output_tokens"`
	// Codex Ultra workflow declarations; raw JSON distinguishes null from absent.
	MultiAgentReasoningEffort json.RawMessage `json:"multi_agent_reasoning_effort"`
	MultiAgentVersion         json.RawMessage `json:"multi_agent_version"`
}

// extractUpstreamModelMetadata recovers the capability fields a listing response
// advertises. Entries without any usable capability field are omitted.
func extractUpstreamModelMetadata(body []byte, grok bool) map[string]UpstreamModelMetadata {
	entries, err := extractUpstreamModelRawEntries(body)
	if err != nil {
		return nil
	}
	selectID := upstreamModelEntryID
	if grok {
		selectID = grokUpstreamModelEntryID
	}
	metadata := make(map[string]UpstreamModelMetadata)
	for _, raw := range entries {
		var entry upstreamModelCapabilityEntry
		if err := json.Unmarshal(raw, &entry); err != nil {
			continue
		}
		modelID := strings.TrimSpace(selectID(entry.upstreamModelEntry))
		if modelID == "" {
			continue
		}
		item := upstreamMetadataFromCapabilityEntry(modelID, entry)
		if upstreamModelMetadataIsUseful(item) {
			metadata[modelID] = item
		}
	}
	if len(metadata) == 0 {
		return nil
	}
	return metadata
}

func extractUpstreamModelRawEntries(body []byte) ([]json.RawMessage, error) {
	var response struct {
		Data   []json.RawMessage `json:"data"`
		Models []json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(body, &response); err == nil && (response.Data != nil || response.Models != nil) {
		entries := make([]json.RawMessage, 0, len(response.Data)+len(response.Models))
		entries = append(entries, response.Data...)
		entries = append(entries, response.Models...)
		return entries, nil
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, fmt.Errorf("parse upstream model catalog: %w", err)
	}
	return entries, nil
}

func upstreamMetadataFromCapabilityEntry(modelID string, entry upstreamModelCapabilityEntry) UpstreamModelMetadata {
	levels := reasoningLevelsFromRawEntries(entry.SupportedReasoningLevels)
	reasoning := entry.Reasoning
	if reasoning == nil && len(levels) > 0 {
		inferred := len(levels) != 1 || levels[0] != "none"
		reasoning = &inferred
	}
	contextWindow := entry.ContextWindow
	if contextWindow <= 0 {
		contextWindow = entry.MaxContextWindow
	}
	defaultReasoningLevel := normalizeReasoningLevel(entry.DefaultReasoningLevel)
	if defaultReasoningLevel == "" && len(levels) > 0 {
		defaultReasoningLevel = levels[0]
	}
	displayName := strings.TrimSpace(entry.DisplayName)
	if displayName == "" && strings.TrimSpace(entry.Name) != "" && strings.TrimSpace(entry.Name) != modelID {
		displayName = strings.TrimSpace(entry.Name)
	}
	return UpstreamModelMetadata{
		ID:                       modelID,
		DisplayName:              displayName,
		Description:              strings.TrimSpace(entry.Description),
		Reasoning:                reasoning,
		DefaultReasoningLevel:    defaultReasoningLevel,
		SupportedReasoningLevels: levels,
		InputModalities:          normalizeCodexInputModalities(entry.InputModalities),
		ContextWindow:            contextWindow,
		MaxOutputTokens:          entry.MaxOutputTokens,

		MultiAgentReasoningEffort: trimCodexWorkflowRaw(entry.MultiAgentReasoningEffort),
		MultiAgentVersion:         trimCodexWorkflowRaw(entry.MultiAgentVersion),
	}
}

// trimCodexWorkflowRaw keeps a provider-declared Codex workflow value (including
// an explicit null) while collapsing an absent field to nil.
func trimCodexWorkflowRaw(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	return append(json.RawMessage(nil), trimmed...)
}

func reasoningLevelsFromRawEntries(entries []json.RawMessage) []string {
	levels := make([]string, 0, len(entries))
	for _, raw := range entries {
		var effort string
		if err := json.Unmarshal(raw, &effort); err == nil {
			levels = append(levels, effort)
			continue
		}
		var level struct {
			Effort string `json:"effort"`
		}
		if err := json.Unmarshal(raw, &level); err == nil {
			levels = append(levels, level.Effort)
		}
	}
	return normalizeReasoningLevels(levels)
}

func upstreamModelMetadataIsUseful(metadata UpstreamModelMetadata) bool {
	return strings.TrimSpace(metadata.DisplayName) != "" ||
		strings.TrimSpace(metadata.Description) != "" ||
		metadata.Reasoning != nil ||
		len(metadata.SupportedReasoningLevels) > 0 ||
		len(metadata.InputModalities) > 0 ||
		metadata.ContextWindow > 0 ||
		metadata.MaxOutputTokens > 0 ||
		len(metadata.MultiAgentReasoningEffort) > 0 ||
		len(metadata.MultiAgentVersion) > 0
}

func extractUpstreamModelIDsWithSelector(body []byte, selectID func(upstreamModelEntry) string) ([]string, error) {
	var response struct {
		Data   []upstreamModelEntry `json:"data"`
		Models []upstreamModelEntry `json:"models"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		var arrayResponse []upstreamModelEntry
		if arrayErr := json.Unmarshal(body, &arrayResponse); arrayErr != nil {
			return nil, fmt.Errorf("parse upstream model list: %w", err)
		}

		models := make([]string, 0, len(arrayResponse))
		for _, entry := range arrayResponse {
			models = append(models, selectID(entry))
		}
		return dedupeAndSortModelIDs(models), nil
	}

	models := make([]string, 0, len(response.Data)+len(response.Models))
	for _, entry := range response.Data {
		models = append(models, selectID(entry))
	}
	for _, entry := range response.Models {
		models = append(models, selectID(entry))
	}

	if len(models) == 0 {
		var arrayResponse []upstreamModelEntry
		if err := json.Unmarshal(body, &arrayResponse); err == nil {
			for _, entry := range arrayResponse {
				models = append(models, selectID(entry))
			}
		}
	}

	return dedupeAndSortModelIDs(models), nil
}

func grokUpstreamModelEntryID(entry upstreamModelEntry) string {
	candidates := []string{entry.Model, entry.ModelID, entry.ModelIDSnake, entry.ID}
	if len(entry.Meta) > 0 {
		var meta upstreamModelEntryMetadata
		if err := json.Unmarshal(entry.Meta, &meta); err == nil {
			candidates = append(candidates, meta.Model, meta.ModelID, meta.ModelIDSnake, meta.ID, meta.Name)
		}
	}
	candidates = append(candidates, entry.Slug, entry.Name)
	for _, candidate := range candidates {
		if modelID := strings.TrimSpace(candidate); modelID != "" {
			return strings.TrimPrefix(modelID, "models/")
		}
	}
	return ""
}

func upstreamModelEntryID(entry upstreamModelEntry) string {
	modelID := strings.TrimSpace(entry.ID)
	if modelID == "" {
		// Codex model manifests identify entries by slug rather than id.
		modelID = strings.TrimSpace(entry.Slug)
	}
	if modelID == "" {
		modelID = strings.TrimSpace(entry.Name)
	}
	return strings.TrimPrefix(modelID, "models/")
}

func dedupeAndSortModelIDs(models []string) []string {
	seen := make(map[string]struct{}, len(models))
	result := make([]string, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		if _, exists := seen[model]; exists {
			continue
		}
		seen[model] = struct{}{}
		result = append(result, model)
	}
	sort.Strings(result)
	return result
}
