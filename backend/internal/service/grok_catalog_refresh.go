package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

const (
	// grokCatalogRefreshTimeout bounds one background catalog fetch and its CAS write.
	grokCatalogRefreshTimeout = 15 * time.Second
	// grokCatalogRefreshConcurrency caps background catalog fetches per process.
	grokCatalogRefreshConcurrency = 2
)

// grokOAuthCatalogBaseURL validates the OAuth base URL used by catalog requests.
func grokOAuthCatalogBaseURL(account *Account, cfg *config.Config) (string, error) {
	validator, err := grokBaseURLValidator(account, cfg)
	if err != nil {
		return "", err
	}
	baseURL := strings.TrimSpace(account.GetCredential("base_url"))
	if baseURL == "" {
		baseURL = xai.DefaultCLIBaseURL
	}
	return validateGrokCatalogBaseURL(baseURL, validator)
}

// grokOAuthCatalogModelsURL returns the validated models URL for the current account state.
func grokOAuthCatalogModelsURL(account *Account, cfg *config.Config) (string, error) {
	if account == nil || !account.IsGrokOAuth() {
		return "", errGrokCatalogInvalidModelsURL
	}
	base, err := grokOAuthCatalogBaseURL(account, cfg)
	if err != nil {
		return "", errGrokCatalogInvalidModelsURL
	}
	return buildOpenAIModelsURL(base), nil
}

// scheduleGrokCatalogRefresh starts at most one background catalog refresh per
// account. It only runs for a token already issued by the eligibility-gated
// request path, and it never blocks the billing probe that called it.
func (s *GrokQuotaService) scheduleGrokCatalogRefresh(account *Account, token, proxyURL string) {
	if s == nil || account == nil || account.ID <= 0 {
		return
	}
	if _, ok := s.accountRepo.(GrokCatalogGuardedSnapshotRepository); !ok {
		return
	}
	accountID := account.ID
	snapshot := *account

	s.catalogMu.Lock()
	if s.catalogInFlight == nil {
		s.catalogInFlight = make(map[int64]struct{})
	}
	if s.catalogSlots == nil {
		s.catalogSlots = make(chan struct{}, grokCatalogRefreshConcurrency)
	}
	if _, running := s.catalogInFlight[accountID]; running {
		s.catalogMu.Unlock()
		return
	}
	select {
	case s.catalogSlots <- struct{}{}:
	default:
		s.catalogMu.Unlock()
		slog.Debug("grok_catalog_refresh_skipped", "account_id", accountID, "reason", "concurrency_limit")
		return
	}
	s.catalogInFlight[accountID] = struct{}{}
	s.catalogMu.Unlock()

	go func() {
		defer func() {
			s.catalogMu.Lock()
			delete(s.catalogInFlight, accountID)
			s.catalogMu.Unlock()
			<-s.catalogSlots
		}()
		ctx, cancel := context.WithTimeout(context.Background(), grokCatalogRefreshTimeout)
		defer cancel()
		outcome := s.refreshGrokCatalog(ctx, &snapshot, token, proxyURL)
		slog.Debug("grok_catalog_refresh_finished", "account_id", accountID, "outcome", outcome)
	}()
}

// grokCatalogFailureCooldown stops a failed account and scope from refetching
// on every billing probe. A changed endpoint produces a new scope and is not blocked.
const grokCatalogFailureCooldown = 10 * time.Minute

// errGrokCatalogScopeChanged reports that the account no longer matches the
// scope the fetch was made for. The guard returns it, and nothing is written.
var errGrokCatalogScopeChanged = errors.New("grok model catalog scope changed")

type grokCatalogCooldownKey struct {
	accountID   int64
	fingerprint string
}

// refreshGrokCatalog fetches the model list and persists it through the guarded
// CAS store. It returns a short outcome label for logs and tests.
func (s *GrokQuotaService) refreshGrokCatalog(ctx context.Context, account *Account, token, proxyURL string) string {
	started := time.Now().UTC()
	modelsURL, err := grokOAuthCatalogModelsURL(account, s.cfg)
	if err != nil {
		return "invalid_destination"
	}
	scope, err := NewGrokCatalogScope(account.ID, account.Type, modelsURL)
	if err != nil {
		return "invalid_destination"
	}
	if grokObservedSnapshotFresh(parseGrokObservedModels(account.Extra), scope, started) {
		return "fresh"
	}
	key := grokCatalogCooldownKey{accountID: account.ID, fingerprint: scope.Fingerprint}
	if s.grokCatalogCoolingDown(key, started) {
		return "cooldown"
	}
	// The proxy ID is taken from the same snapshot the outbound request uses. A
	// later proxy swap makes the response stale, so the guard must reject it.
	requestProxyID := cloneGrokCatalogProxyID(account.ProxyID)
	req, err := newGrokCatalogModelsRequest(ctx, account, modelsURL, token)
	if err != nil {
		return "request_build_failed"
	}
	models, fetchErr := s.fetchGrokCatalogModels(ctx, account, req, proxyURL)
	if fetchErr != nil {
		s.recordGrokCatalogFailure(key, started)
	}
	observation := buildGrokCatalogObservation(account, req, started, models, fetchErr)

	// The guard runs on every CAS attempt's fresh read, so an endpoint or
	// eligibility change in the gap rejects the write instead of persisting it.
	if _, err := persistGrokCatalogObservationGuarded(ctx, s.accountRepo, account.ID, observation, s.grokCatalogScopeGuard(account.ID, scope, requestProxyID)); err != nil {
		if errors.Is(err, errGrokCatalogScopeChanged) {
			slog.Info("grok_catalog_refresh_scope_stale", "account_id", account.ID)
			return "scope_stale"
		}
		// Repository errors can include connection URLs or credentials.
		slog.Warn("grok_catalog_refresh_not_saved", "account_id", account.ID, "error_code", "persistence")
		s.recordGrokCatalogFailure(key, started)
		return "persist_failed"
	}
	return observation.Attempt.Status
}

// grokCatalogScopeGuard rebuilds the endpoint scope from each freshly read account.
// requestProxyID is the proxy from the snapshot that sent the request. The reread
// must still match it, and the write is fenced on that same value.
func (s *GrokQuotaService) grokCatalogScopeGuard(accountID int64, scope *GrokCatalogScope, requestProxyID *int64) grokCatalogGuardFunc {
	return func(current *Account) (GrokCatalogGuard, error) {
		if current == nil || current.ID != accountID {
			return GrokCatalogGuard{}, errGrokCatalogScopeChanged
		}
		if grokOAuthRequestAccountEligibilityError(current) != nil {
			return GrokCatalogGuard{}, errGrokCatalogScopeChanged
		}
		if !grokCatalogSameProxyID(current.ProxyID, requestProxyID) {
			return GrokCatalogGuard{}, errGrokCatalogScopeChanged
		}
		modelsURL, err := grokOAuthCatalogModelsURL(current, s.cfg)
		if err != nil {
			return GrokCatalogGuard{}, errGrokCatalogScopeChanged
		}
		now, err := NewGrokCatalogScope(current.ID, current.Type, modelsURL)
		if err != nil || now.Fingerprint != scope.Fingerprint {
			return GrokCatalogGuard{}, errGrokCatalogScopeChanged
		}
		return GrokCatalogGuard{
			Type:        current.Type,
			Status:      current.Status,
			Schedulable: current.Schedulable,
			ProxyID:     cloneGrokCatalogProxyID(requestProxyID),
			BaseURL:     current.GetCredential("base_url"),
		}, nil
	}
}

func cloneGrokCatalogProxyID(id *int64) *int64 {
	if id == nil {
		return nil
	}
	value := *id
	return &value
}

func grokCatalogSameProxyID(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func (s *GrokQuotaService) grokCatalogCoolingDown(key grokCatalogCooldownKey, now time.Time) bool {
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	until, ok := s.catalogCooldown[key]
	if !ok {
		return false
	}
	if now.Before(until) {
		return true
	}
	delete(s.catalogCooldown, key)
	return false
}

func (s *GrokQuotaService) recordGrokCatalogFailure(key grokCatalogCooldownKey, now time.Time) {
	s.catalogMu.Lock()
	defer s.catalogMu.Unlock()
	if s.catalogCooldown == nil {
		s.catalogCooldown = make(map[grokCatalogCooldownKey]time.Time)
	}
	for k, until := range s.catalogCooldown {
		if !now.Before(until) {
			delete(s.catalogCooldown, k)
		}
	}
	s.catalogCooldown[key] = now.Add(grokCatalogFailureCooldown)
}

// fetchGrokCatalogModels mirrors the manual catalog response rules: HTTP 200
// only, bounded body, and models filtered against the request token.
func (s *GrokQuotaService) fetchGrokCatalogModels(ctx context.Context, account *Account, req *http.Request, proxyURL string) ([]string, error) {
	resp, err := doUpstreamModelsTransport(s.httpUpstream, s.tlsFPProfileService, req, proxyURL, account)
	if err != nil {
		return nil, newUpstreamModelSyncUpstreamError("Failed to request upstream model list", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &UpstreamModelSyncError{Kind: UpstreamModelSyncErrorUpstream, Message: fmt.Sprintf("Upstream model list request failed with HTTP %d", resp.StatusCode), StatusCode: resp.StatusCode}
	}
	bodyLimit := resolveModelsListReadLimit(s.cfg)
	body, err := readUpstreamResponseBodyLimited(resp.Body, bodyLimit)
	if errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
		return nil, newUpstreamModelSyncUpstreamError("Upstream model list response is too large", err)
	}
	if err != nil {
		return nil, newUpstreamModelSyncUpstreamError("Failed to read upstream model list", err)
	}
	models, err := extractGrokUpstreamModelIDs(body)
	if err != nil && !errors.Is(err, errGrokCatalogEmpty) {
		return nil, newUpstreamModelSyncUpstreamError("Upstream model list response was not valid JSON", err)
	}
	models = filteredGrokCatalogIDs(account, models, strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	if len(models) == 0 {
		return nil, newUpstreamModelSyncUpstreamError("Upstream returned no supported models", errGrokCatalogEmpty)
	}
	return models, nil
}
