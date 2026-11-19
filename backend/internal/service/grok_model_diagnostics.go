package service

import (
	"context"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const (
	grokModelDiagnosticStateUnknown       = "unknown"
	grokModelDiagnosticStateFresh         = "fresh"
	grokModelDiagnosticStateStale         = "stale"
	grokModelDiagnosticStateSourceChanged = "source_changed"

	grokModelDiagnosticStatusListed       = "listed"
	grokModelDiagnosticStatusNotListed    = "not_listed"
	grokModelDiagnosticStatusUnverifiable = "unverifiable"
	grokModelDiagnosticStatusOutOfScope   = "out_of_scope"
)

// GrokModelDiagnosticItem is one local mapping compared with an account catalog.
type GrokModelDiagnosticItem struct {
	Requested string `json:"requested"`
	Upstream  string `json:"upstream,omitempty"`
	Status    string `json:"status"`
}

// GrokModelDiagnostics is an admin-only view of catalog trust and mapping
// differences. It never changes routing or the stored account.
type GrokModelDiagnostics struct {
	State       string                    `json:"state"`
	Source      string                    `json:"source,omitempty"`
	Endpoint    string                    `json:"endpoint,omitempty"`
	FetchedAt   string                    `json:"fetched_at,omitempty"`
	ExpiresAt   string                    `json:"expires_at,omitempty"`
	Models      []string                  `json:"models"`
	LastAttempt *GrokCatalogAttempt       `json:"last_attempt,omitempty"`
	Mappings    []GrokModelDiagnosticItem `json:"mappings"`
}

// EvaluateGrokModelDiagnostics compares one account's saved mapping with a
// catalog observation. account and snapshot are not modified. Only a fresh,
// same-scope text catalog can report not_listed; other states may show the
// historical model list without claiming that something is currently absent.
func EvaluateGrokModelDiagnostics(account *Account, current *GrokCatalogScope, snapshot *GrokObservedModelsSnapshot, now time.Time) *GrokModelDiagnostics {
	diag := &GrokModelDiagnostics{
		State:    grokModelDiagnosticStateUnknown,
		Models:   []string{},
		Mappings: []GrokModelDiagnosticItem{},
	}
	if current != nil {
		diag.Endpoint = safeGrokCatalogEndpoint(current.Endpoint)
	}
	if snapshot != nil {
		diag.Models = filteredGrokCatalogIDs(account, snapshot.Models, "")
		diag.LastAttempt = safeGrokCatalogAttempt(snapshot.LastAttempt)
		safeSnapshot := *snapshot
		safeSnapshot.Models = diag.Models
		snapshot = &safeSnapshot
		if snapshot.Source == "upstream_v1_models" {
			diag.Source = "upstream"
		}
	}
	state, fetched, haveFetched := grokModelDiagnosticState(current, snapshot, now)
	diag.State = state
	if haveFetched {
		diag.FetchedAt = fetched.UTC().Format(time.RFC3339Nano)
		diag.ExpiresAt = fetched.UTC().Add(grokObservedModelsTTL).Format(time.RFC3339Nano)
	}
	diag.Mappings = grokDiagnosticMappings(account, state, grokDiagnosticCatalogSet(diag.Models))
	return diag
}

// GetGrokModelDiagnostics builds the models URL that a sync would use and
// compares it with the stored observation. It does not fetch a token, send
// HTTP, or write the account. Non-Grok accounts return nil.
func (s *AccountTestService) GetGrokModelDiagnostics(ctx context.Context, account *Account) *GrokModelDiagnostics {
	if s == nil || account == nil || !account.IsGrok() {
		return nil
	}
	return EvaluateGrokModelDiagnostics(account, s.grokModelDiagnosticsScope(ctx, account), parseGrokObservedModels(account.Extra), time.Now().UTC())
}

func (s *AccountTestService) grokModelDiagnosticsScope(ctx context.Context, account *Account) *GrokCatalogScope {
	modelsURL, err := s.grokModelDiagnosticsModelsURL(ctx, account)
	if err != nil || strings.TrimSpace(modelsURL) == "" {
		return nil
	}
	scope, err := NewGrokCatalogScope(account.ID, account.Type, modelsURL)
	if err != nil {
		return nil
	}
	return scope
}

func (s *AccountTestService) grokModelDiagnosticsModelsURL(ctx context.Context, account *Account) (string, error) {
	if s == nil || account == nil {
		return "", errGrokCatalogInvalidModelsURL
	}
	baseURL, err := s.grokModelDiagnosticsBaseURL(ctx, account)
	if err != nil {
		return "", err
	}
	return buildOpenAIModelsURL(baseURL), nil
}

func (s *AccountTestService) grokModelDiagnosticsBaseURL(_ context.Context, account *Account) (string, error) {
	switch account.Type {
	case AccountTypeAPIKey:
		return validateGrokCatalogBaseURL(account.GetGrokBaseURL(), s.validateUpstreamBaseURL)
	case AccountTypeOAuth:
		validator, err := grokBaseURLValidator(account, s.cfg)
		if err != nil {
			return "", err
		}
		baseURL := strings.TrimSpace(account.GetCredential("base_url"))
		if baseURL == "" {
			baseURL = xai.DefaultCLIBaseURL
		}
		return validateGrokCatalogBaseURL(baseURL, validator)
	default:
		return "", errGrokCatalogInvalidModelsURL
	}
}

func validateGrokCatalogBaseURL(raw string, validate xai.BaseURLValidator) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") {
		return "", errGrokCatalogInvalidModelsURL
	}
	// The shared transport adds existing CLI headers based on the hostname.
	// Do not let a catalog request reach that hostname over an untrusted origin.
	if isGrokCLIProxyTarget(raw) && (u.Scheme != "https" || (u.Port() != "" && u.Port() != "443")) {
		return "", errGrokCatalogInvalidModelsURL
	}
	base, err := validate(raw)
	if err != nil {
		return "", errGrokCatalogInvalidModelsURL
	}
	return base, nil
}

func grokModelDiagnosticState(current *GrokCatalogScope, snapshot *GrokObservedModelsSnapshot, now time.Time) (string, time.Time, bool) {
	fetched, fetchedOK := time.Time{}, false
	if snapshot != nil {
		if parsed, ok := parseGrokCatalogTimestamp(snapshot.FetchedAt); ok && !parsed.After(now) {
			fetched, fetchedOK = parsed, true
		}
	}
	if current == nil || strings.TrimSpace(current.Fingerprint) == "" {
		return grokModelDiagnosticStateUnknown, fetched, fetchedOK
	}
	if snapshot == nil || snapshot.Scope == nil || strings.TrimSpace(snapshot.Scope.Fingerprint) == "" || !grokCatalogHasModelID(snapshot.Models) {
		return grokModelDiagnosticStateUnknown, fetched, fetchedOK
	}
	if !fetchedOK || fetched.After(now) {
		return grokModelDiagnosticStateUnknown, time.Time{}, false
	}
	if snapshot.Scope.Fingerprint != current.Fingerprint {
		return grokModelDiagnosticStateSourceChanged, fetched, true
	}
	if now.Sub(fetched) >= grokObservedModelsTTL {
		return grokModelDiagnosticStateStale, fetched, true
	}
	return grokModelDiagnosticStateFresh, fetched, true
}

func grokDiagnosticCatalogSet(models []string) map[string]struct{} {
	set := make(map[string]struct{}, len(models))
	for _, model := range models {
		canonical := strings.TrimSpace(model)
		if canonical == "" {
			continue
		}
		set[canonical] = struct{}{}
	}
	return set
}

func grokDiagnosticMappings(account *Account, state string, catalog map[string]struct{}) []GrokModelDiagnosticItem {
	items := []GrokModelDiagnosticItem{}
	if account == nil {
		return items
	}
	opts := xai.RuntimeModelMappingOptions()
	raw, _ := account.Credentials["model_mapping"].(map[string]any)
	mapping := account.resolveModelMapping(raw, opts)
	if len(mapping) == 0 {
		return items
	}
	keys := make([]string, 0, len(mapping))
	for key := range mapping {
		if !grokCatalogSafeID(account, key) {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		target := mapping[key]
		if !grokCatalogSafeID(account, target) {
			target = ""
		}
		items = append(items, grokDiagnosticItem(key, target, opts.DefaultText, state, catalog))
	}
	return items
}

func grokDiagnosticItem(requested, target, defaultText, state string, catalog map[string]struct{}) GrokModelDiagnosticItem {
	item := GrokModelDiagnosticItem{Requested: requested, Status: grokModelDiagnosticStatusUnverifiable}
	if strings.Contains(requested, "*") || strings.Contains(target, "*") {
		return item
	}
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return item
	}
	if grokDiagnosticIndependentCapability(trimmed) {
		item.Upstream = xai.ResolveGrokTextResponsesModelID(trimmed, defaultText)
		item.Status = grokModelDiagnosticStatusOutOfScope
		return item
	}
	// Bare aliases do not identify a single protocol model across forwards.
	// Display them literally, not as evidence about the runtime default.
	switch strings.ToLower(xai.StripGrokProviderPrefix(trimmed)) {
	case "grok", "grok-latest":
		item.Upstream = trimmed
		return item
	}
	canonical := xai.ResolveGrokTextResponsesModelID(trimmed, defaultText)
	item.Upstream = canonical
	_, inCatalog := catalog[canonical]
	switch {
	case inCatalog && (state == grokModelDiagnosticStateFresh || state == grokModelDiagnosticStateStale):
		item.Status = grokModelDiagnosticStatusListed
	case state == grokModelDiagnosticStateFresh && xai.IsGrokTextResponsesModelID(trimmed):
		item.Status = grokModelDiagnosticStatusNotListed
	default:
		item.Status = grokModelDiagnosticStatusUnverifiable
	}
	return item
}

// The endpoint is display-only. Custom paths, query strings, userinfo and
// fragments can carry credentials; only show the origin and known list paths.
func safeGrokCatalogEndpoint(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	endpoint := u.Scheme + "://" + strings.ToLower(u.Host)
	switch u.EscapedPath() {
	case "/v1/models", "/models":
		endpoint += u.EscapedPath()
	}
	return endpoint
}

func safeGrokCatalogAttempt(attempt *GrokCatalogAttempt) *GrokCatalogAttempt {
	if attempt == nil {
		return nil
	}
	switch attempt.Status {
	case grokCatalogStatusSuccess, grokCatalogStatusFailed, grokCatalogStatusConfiguredFallback:
	default:
		return nil
	}
	out := &GrokCatalogAttempt{Status: attempt.Status}
	started, startedOK := parseGrokCatalogTimestamp(attempt.StartedAt)
	finished, finishedOK := parseGrokCatalogTimestamp(attempt.FinishedAt)
	if !startedOK || !finishedOK || finished.Before(started) {
		return nil
	}
	out.StartedAt, out.FinishedAt = started.UTC().Format(time.RFC3339Nano), finished.UTC().Format(time.RFC3339Nano)
	switch attempt.ErrorCode {
	case "configuration", "http_error", "transport", "invalid_response", "empty_catalog", "too_large", "persistence":
		out.ErrorCode = attempt.ErrorCode
	}
	if attempt.Scope != nil {
		switch attempt.Scope.AccountType {
		case AccountTypeOAuth, AccountTypeAPIKey:
			out.Scope = &GrokCatalogScope{AccountID: attempt.Scope.AccountID, AccountType: attempt.Scope.AccountType, Endpoint: safeGrokCatalogEndpoint(attempt.Scope.Endpoint)}
		}
	}
	return out
}

func grokCatalogSafeID(account *Account, raw string) bool {
	id := strings.TrimSpace(raw)
	if len(id) == 0 || len(id) > 256 || strings.Contains(id, "://") {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || strings.ContainsRune("-_.:/+*@", c)) {
			return false
		}
	}
	if account != nil {
		for _, key := range SensitiveCredentialKeys {
			if grokCatalogIDContainsSecret(id, account.GetCredential(key)) {
				return false
			}
		}
	}
	return true
}

func grokCatalogIDContainsSecret(id, secret string) bool {
	secret = strings.TrimSpace(secret)
	return secret != "" && (id == secret || len(secret) >= 6 && strings.Contains(id, secret))
}

func filteredGrokCatalogIDs(account *Account, raw []string, requestToken string) []string {
	ids := make([]string, 0, len(raw))
	for _, id := range raw {
		if grokCatalogSafeID(account, id) && !grokCatalogIDContainsSecret(id, requestToken) {
			ids = append(ids, strings.TrimSpace(id))
		}
	}
	return ids
}

func grokDiagnosticIndependentCapability(model string) bool {
	normalized := strings.ToLower(strings.TrimSpace(xai.StripGrokProviderPrefix(model)))
	if normalized == "" {
		return false
	}
	if xai.IsGrokImagineModel(normalized) {
		return true
	}
	switch {
	case strings.Contains(normalized, "voice"),
		strings.Contains(normalized, "realtime"),
		strings.Contains(normalized, "audio"),
		strings.Contains(normalized, "video"),
		strings.HasPrefix(normalized, "tts"),
		strings.HasPrefix(normalized, "stt"),
		strings.Contains(normalized, "-tts"),
		strings.Contains(normalized, "-stt"),
		strings.Contains(normalized, "/tts"),
		strings.Contains(normalized, "/stt"):
		return true
	default:
		return false
	}
}
