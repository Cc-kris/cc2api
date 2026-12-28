package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/tidwall/gjson"
)

const (
	CNQuotaSnapshotExtraKey = "cn_quota_snapshot"
	cnQuotaSnapshotTTL      = 5 * time.Minute
	cnQuotaNegativeTTL      = time.Minute
	cnQuotaFetchTimeout     = 45 * time.Second
)

var errCNQuotaCredential = errors.New("quota credential invalid or rejected")
var errCNQuotaReload = errors.New("quota account reload failed")

var quotaErrorURLPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)

// CNProviderQuotaSnapshot is the provider-neutral quota/balance contract.
// Unknown/failed snapshots never imply zero remaining balance.
type CNProviderQuotaSnapshot struct {
	Source             string                               `json:"source,omitempty"`
	State              string                               `json:"state"` // fresh, stale, failed, error, degraded, unknown
	Available          *bool                                `json:"available,omitempty"`
	Balances           []CNProviderBalanceEntry             `json:"balances,omitempty"`
	Remaining          *float64                             `json:"remaining,omitempty"`
	Limit              *float64                             `json:"limit,omitempty"`
	Unit               string                               `json:"unit,omitempty"`
	WindowStart        *time.Time                           `json:"window_start,omitempty"`
	ResetAt            *time.Time                           `json:"reset_at,omitempty"`
	FetchedAt          time.Time                            `json:"fetched_at"`
	ExpiresAt          *time.Time                           `json:"expires_at,omitempty"`
	NegativeCacheUntil *time.Time                           `json:"negative_cache_until,omitempty"`
	Error              string                               `json:"error,omitempty"`
	RateLimits         map[string]CNProviderRateLimitWindow `json:"rate_limits,omitempty"`
	Tiers              []CNQuotaTier                        `json:"tiers,omitempty"`
	// balanceInvalid marks a response whose balance field was present but not
	// numeric. The stored balance is kept instead of being replaced by nil.
	balanceInvalid bool
	// extraUpdates / clineSubscribed / clineBalanceUSD / commandCodeUsage are
	// transient fetch artifacts consumed during persistence and never serialized.
	extraUpdates     map[string]any    `json:"-"`
	clineSubscribed  *bool             `json:"-"`
	clineBalanceUSD  *float64          `json:"-"`
	commandCodeUsage *commandCodeUsage `json:"-"`
}

// CNProviderQuotaDisplay is the account UI projection of a quota snapshot.
// It omits probe URLs, upstream errors, cache metadata and raw rate-limit headers.
type CNProviderQuotaDisplay struct {
	State     string        `json:"state"`
	Remaining *float64      `json:"remaining"`
	Limit     *float64      `json:"limit"`
	Unit      *string       `json:"unit"`
	ResetAt   *time.Time    `json:"reset_at"`
	Tiers     []CNQuotaTier `json:"tiers,omitempty"`
}

func (s *CNProviderQuotaSnapshot) display(now time.Time) *CNProviderQuotaDisplay {
	if s == nil {
		return nil
	}
	copy := *s
	copy.normalize(now)
	out := &CNProviderQuotaDisplay{State: copy.State}
	if copy.State == "fresh" || copy.State == "stale" {
		out.Remaining, out.Limit, out.ResetAt, out.Tiers = copy.Remaining, copy.Limit, copy.ResetAt, copy.Tiers
		if copy.Unit != "" {
			out.Unit = &copy.Unit
		}
	}
	return out
}

// CNProviderQuotaDisplay returns cached quota without refreshing the provider.
func (a *Account) CNProviderQuotaDisplay() *CNProviderQuotaDisplay {
	if a == nil || IsOllamaCloudUsageAccount(a) || IsOpenCodeGoUsageAccount(a) {
		return nil
	}
	if !isDomesticOpenAICompatiblePlatform(a.Platform) && !a.IsCline() && !a.IsCommandCode() {
		return nil
	}
	raw := a.Extra[CNQuotaSnapshotExtraKey]
	if raw == nil {
		return nil
	}
	return decodeCNQuotaSnapshot(raw).display(time.Now())
}

func (s *CNProviderQuotaSnapshot) normalize(now time.Time) {
	if s == nil {
		return
	}
	if s.State == "fresh" && s.ExpiresAt != nil && !now.Before(*s.ExpiresAt) {
		s.State = "stale"
	}
	if s.State == "" {
		s.State = "unknown"
	}
}

type CNProviderQuotaFetcher interface {
	FetchQuota(ctx context.Context, account *Account) (*CNProviderQuotaSnapshot, error)
}

type cnQuotaCacheEntry struct {
	snapshot *CNProviderQuotaSnapshot
	err      error
	at       time.Time
}

// CNProviderQuotaService owns cache, negative cache and persistence.
type CNProviderQuotaService struct {
	accountRepo      AccountRepository
	fetcher          CNProviderQuotaFetcher
	balanceThreshold float64
	mu               sync.Mutex
	cache            map[int64]cnQuotaCacheEntry
	inflight         map[int64]*cnQuotaFlight
}

func NewCNProviderQuotaService(accountRepo AccountRepository, fetcher CNProviderQuotaFetcher) *CNProviderQuotaService {
	return &CNProviderQuotaService{accountRepo: accountRepo, fetcher: fetcher, cache: make(map[int64]cnQuotaCacheEntry), inflight: make(map[int64]*cnQuotaFlight)}
}

type cnQuotaFlight struct {
	done      chan struct{}
	scheduler bool
	persist   bool // guarded by mu until the fetch finishes
	snapshot  *CNProviderQuotaSnapshot
	err       error
}

type cnQuotaLookup struct {
	force   bool
	monitor bool
	reload  AccountRepository // scheduler only; never send a list/scheduler snapshot's credentials
}

// QueryUsageForAccount probes a validated Coding account without loading it again.
func (s *CNProviderQuotaService) QueryUsageForAccount(ctx context.Context, account *Account) (*CNProviderQuotaSnapshot, error) {
	if s == nil {
		return nil, errors.New("quota resolver unavailable")
	}
	if account == nil || account.ID <= 0 || account.GetCodingPlanProvider() == "" {
		return nil, ErrChannelMonitorAccountNotSupportable
	}
	return s.monitorSnapshot(ctx, account)
}

func cnMonitorErrorState(err error) string {
	if errors.Is(err, errCNQuotaCredential) {
		return "failed"
	}
	return "error"
}

func (s *CNProviderQuotaService) monitorSnapshot(ctx context.Context, account *Account) (*CNProviderQuotaSnapshot, error) {
	snap, err := s.getSnapshot(ctx, account, cnQuotaLookup{monitor: true})
	// Project onto the caller's copy, leaving the ordinary negative cache intact.
	if snap != nil && err != nil {
		snap.State = cnMonitorErrorState(err)
	}
	return snap, err
}

// GetSnapshot returns a read-only snapshot. Ordinary reads and monitor reads
// share the account-ID flight, including forced refreshes while in progress.
func (s *CNProviderQuotaService) GetSnapshot(ctx context.Context, account *Account, force bool) (*CNProviderQuotaSnapshot, error) {
	return s.getSnapshot(ctx, account, cnQuotaLookup{force: force})
}

func (s *CNProviderQuotaService) cachedSnapshot(account *Account, now time.Time, monitor bool) (*CNProviderQuotaSnapshot, error) {
	if entry, ok := s.cache[account.ID]; ok {
		ttl := cnQuotaSnapshotTTL
		if entry.err != nil {
			ttl = cnQuotaNegativeTTL
		}
		if now.Sub(entry.at) < ttl {
			// Expiration can precede the local TTL. Only normalize a private copy.
			snap := cloneCNQuotaSnapshot(entry.snapshot)
			snap.normalize(now)
			return snap, entry.err
		}
		delete(s.cache, account.ID)
	}
	if raw := account.Extra[CNQuotaSnapshotExtraKey]; raw != nil {
		snap := decodeCNQuotaSnapshot(raw)
		if snap != nil && snap.State == "fresh" && snap.ExpiresAt != nil && now.Before(*snap.ExpiresAt) && now.Sub(snap.FetchedAt) < cnQuotaSnapshotTTL {
			if !monitor {
				s.cache[account.ID] = cnQuotaCacheEntry{snapshot: cloneCNQuotaSnapshot(snap), at: snap.FetchedAt}
			}
			return snap, nil
		}
	}
	return nil, nil
}

func (s *CNProviderQuotaService) getSnapshot(ctx context.Context, account *Account, lookup cnQuotaLookup) (*CNProviderQuotaSnapshot, error) {
	if account == nil || (IsOllamaCloudUsageAccount(account) && OllamaCloudUsageKeyGroup(account) != "") {
		return &CNProviderQuotaSnapshot{State: "unknown"}, nil
	}
	if !account.IsCNProvider() && !account.IsOpenCodeGoPlan() && !account.clineAccountAPISupported() && !account.commandCodeUsageSupported() {
		return &CNProviderQuotaSnapshot{State: "unknown"}, nil
	}
	id := account.ID
	for {
		s.mu.Lock()
		if !lookup.force {
			if snap, err := s.cachedSnapshot(account, time.Now(), lookup.monitor); snap != nil {
				s.mu.Unlock()
				return snap, err
			}
		}
		if f := s.inflight[id]; f != nil {
			// A scheduler refresh must never adopt a probe using caller-supplied
			// credentials. Serialize behind that flight and reload by ID instead.
			retry := lookup.reload != nil && !f.scheduler
			if !lookup.monitor && !retry {
				f.persist = true
			}
			s.mu.Unlock()
			select {
			case <-f.done:
				if retry {
					lookup.force = true
					continue
				}
				return cloneCNQuotaSnapshot(f.snapshot), f.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		f := &cnQuotaFlight{done: make(chan struct{}), scheduler: lookup.reload != nil, persist: !lookup.monitor}
		s.inflight[id] = f
		s.mu.Unlock()

		f.snapshot, f.err = s.fetchSnapshot(ctx, account, lookup)
		s.mu.Lock()
		// A regular caller joining a monitor flight still gets ordinary cache
		// and persistence semantics. A monitor alone never writes either one.
		if f.persist && f.snapshot != nil {
			extraUpdates := f.snapshot.extraUpdates
			clineSubscribed := f.snapshot.clineSubscribed
			clineBalanceUSD := f.snapshot.clineBalanceUSD
			ccUsage := f.snapshot.commandCodeUsage
			fetchErr := f.err
			s.mu.Unlock()
			if s.accountRepo != nil {
				persistUpdates := map[string]any{CNQuotaSnapshotExtraKey: f.snapshot}
				for key, value := range extraUpdates {
					persistUpdates[key] = value
				}
				if err := s.accountRepo.UpdateExtra(ctx, id, persistUpdates); err != nil {
					f.err = fmt.Errorf("persist quota snapshot: %w", err)
					f.snapshot = cloneCNQuotaSnapshot(f.snapshot)
					f.snapshot.State = "degraded"
					f.snapshot.Error = sanitizeQuotaError(f.err)
				} else {
					mergeAccountExtra(account, persistUpdates)
				}
			}
			if fetchErr == nil {
				if account.IsCline() && clineSubscribed != nil {
					s.applyClineWallets(ctx, account, *clineSubscribed, f.snapshot.Tiers, clineBalanceUSD, s.balanceThreshold, f.snapshot.FetchedAt)
				}
				if account.IsCommandCode() && ccUsage != nil {
					clearCommandCodeWindowCooldown(ctx, s.accountRepo, account, ccUsage, f.snapshot.FetchedAt)
				}
			}
			s.mu.Lock()
			s.cache[id] = cnQuotaCacheEntry{snapshot: f.snapshot, err: f.err, at: f.snapshot.FetchedAt}
		}
		delete(s.inflight, id)
		close(f.done)
		s.mu.Unlock()
		return cloneCNQuotaSnapshot(f.snapshot), f.err
	}
}

func (s *CNProviderQuotaService) fetchSnapshot(ctx context.Context, account *Account, lookup cnQuotaLookup) (*CNProviderQuotaSnapshot, error) {
	fetchCtx, cancel := context.WithTimeout(ctx, cnQuotaFetchTimeout)
	defer cancel()
	if lookup.reload != nil {
		latest, err := lookup.reload.GetByID(fetchCtx, account.ID)
		if err != nil || latest == nil || latest.ID != account.ID || latest.Platform != account.Platform || latest.Type != AccountTypeAPIKey || IsOllamaCloudUsageAccount(latest) {
			return nil, errCNQuotaReload
		}
		account = latest
	}
	now := time.Now()
	var snap *CNProviderQuotaSnapshot
	var err error
	if s.fetcher == nil {
		err = errors.New("quota fetcher unavailable")
	} else {
		snap, err = s.fetcher.FetchQuota(fetchCtx, account)
	}
	if err == nil && snap != nil && snap.balanceInvalid && snap.Remaining == nil {
		// An unparseable balance is ignored: keep the balance already stored for
		// this account rather than overwriting it with an empty value.
		if prev := decodeCNQuotaSnapshot(account.Extra[CNQuotaSnapshotExtraKey]); prev != nil && prev.Remaining != nil {
			remaining := *prev.Remaining
			snap.Remaining = &remaining
			snap.Balances, snap.Unit = prev.Balances, prev.Unit
			if snap.Available == nil {
				snap.Available = prev.Available
			}
		}
	}
	if err != nil {
		until := now.Add(cnQuotaNegativeTTL)
		snap = &CNProviderQuotaSnapshot{Source: quotaSource(account), State: "failed", FetchedAt: now, NegativeCacheUntil: &until, Error: sanitizeQuotaError(err)}
	}
	if snap == nil {
		err = errors.New("quota provider returned empty snapshot")
		snap = &CNProviderQuotaSnapshot{Source: quotaSource(account), State: "failed", FetchedAt: now, Error: err.Error()}
	}
	snap.Source = firstNonEmptyQuota(snap.Source, quotaSource(account))
	snap.FetchedAt = now
	snap.normalize(now)
	if snap.State == "fresh" && snap.ExpiresAt == nil {
		expires := now.Add(cnQuotaSnapshotTTL)
		snap.ExpiresAt = &expires
	}
	return snap, err
}

func quotaSource(a *Account) string {
	if a == nil {
		return "unknown"
	}
	return a.Platform
}

func cloneCNQuotaSnapshot(in *CNProviderQuotaSnapshot) *CNProviderQuotaSnapshot {
	if in == nil {
		return nil
	}
	out := *in
	return &out
}

func sanitizeQuotaError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	msg = quotaErrorURLPattern.ReplaceAllStringFunc(msg, func(raw string) string {
		trailing := ""
		for len(raw) > 0 && strings.ContainsRune(".,;:)]}", rune(raw[len(raw)-1])) {
			trailing = string(raw[len(raw)-1]) + trailing
			raw = raw[:len(raw)-1]
		}
		return sanitizeQuotaSource(raw) + trailing
	})
	if len(msg) > 256 {
		msg = msg[:256]
	}
	return msg
}

func firstNonEmptyQuota(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// HTTPCNProviderQuotaFetcher supports provider-specific quota_url/balance_url
// configuration and a small common JSON shape. It never logs credentials/body.
type HTTPCNProviderQuotaFetcher struct {
	httpUpstream HTTPUpstream
	cfg          *config.Config
	tlsProfiles  *TLSFingerprintProfileService
}

func NewHTTPCNProviderQuotaFetcher(httpUpstream HTTPUpstream, cfg *config.Config, tlsProfiles *TLSFingerprintProfileService) *HTTPCNProviderQuotaFetcher {
	return &HTTPCNProviderQuotaFetcher{httpUpstream: httpUpstream, cfg: cfg, tlsProfiles: tlsProfiles}
}

func (f *HTTPCNProviderQuotaFetcher) FetchQuota(ctx context.Context, account *Account) (*CNProviderQuotaSnapshot, error) {
	if f == nil || f.httpUpstream == nil || account == nil {
		return nil, errors.New("quota fetcher unavailable")
	}
	if account.IsCline() {
		return f.fetchClineQuotaSnapshot(ctx, account)
	}
	if account.IsCommandCode() {
		return f.fetchCommandCodeQuotaSnapshot(ctx, account, true)
	}
	quotaURL := firstNonEmptyQuota(account.GetCredential("quota_url"), account.GetCredential("balance_url"))
	provider := account.GetCodingPlanProvider()
	builtin := quotaURL == ""
	zhipuOrg := ""
	if builtin {
		switch provider {
		case PlatformKimi:
			quotaURL = kimiQuotaURL(account.codingPlanBaseURL())
		case PlatformOpenCodeGo:
			quotaURL = openCodeGoQuotaURL(account.codingPlanBaseURL())
		case PlatformZhipu:
			quotaURL = zhipuQuotaURL(account.codingPlanBaseURL())
			zhipuOrg = strings.TrimSpace(account.GetCredential("zhipu_organization"))
			if zhipuOrg != "" {
				quotaURL += "?type=2"
			}
		case PlatformMiniMax:
			quotaURL = minimaxQuotaURL(account.codingPlanBaseURL())
		default:
			return nil, errors.New("quota_url is not configured and no official coding endpoint is available")
		}
	}
	url, err := cnValidateProbeURL(f.cfg, quotaURL)
	if err != nil {
		return nil, infraerrors.New(http.StatusForbidden, cnQuotaURLRejected, err.Error())
	}
	// A redirect would require a fresh policy decision before credentials are sent.
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build quota request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if key := account.GetOpenAIApiKey(); key != "" {
		if builtin && provider == PlatformZhipu {
			req.Header.Set("Authorization", key)
		} else {
			req.Header.Set("Authorization", "Bearer "+key)
		}
	}
	if builtin && (provider == PlatformZhipu || provider == PlatformMiniMax) {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept-Language", "en-US,en")
		if provider == PlatformZhipu && zhipuOrg != "" {
			req.Header.Set("bigmodel-organization", zhipuOrg)
			if project := strings.TrimSpace(account.GetCredential("zhipu_project")); project != "" {
				req.Header.Set("bigmodel-project", project)
			}
		}
	}
	profile := (*tlsfingerprint.Profile)(nil)
	if f.tlsProfiles != nil {
		profile = f.tlsProfiles.ResolveTLSProfile(account)
	}
	proxyURL := ""
	if account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := f.httpUpstream.DoWithTLS(req, proxyURL, account.ID, account.Concurrency, profile)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w (HTTP %d)", errCNQuotaCredential, resp.StatusCode)
		}
		return nil, fmt.Errorf("quota endpoint returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("invalid quota response")
	}
	now := time.Now()
	snap := &CNProviderQuotaSnapshot{Source: sanitizeQuotaSource(url), State: "fresh", Unit: "requests", FetchedAt: now}
	balanceKeys := []string{"remaining", "remaining_balance", "balance", "credits"}
	snap.Remaining = numberPointer(raw, balanceKeys...)
	snap.balanceInvalid = snap.Remaining == nil && hasNonNumericField(raw, balanceKeys...)
	if success, ok := raw["success"].(bool); ok && !success {
		if provider == PlatformZhipu {
			return nil, errors.New("zhipu quota response reported failure")
		}
		return nil, errors.New("quota response reported failure")
	}
	if code := numberPointer(raw, "code"); code != nil && *code != 0 && *code != 200 {
		return nil, errors.New("quota response reported failure")
	}
	if provider == PlatformMiniMax {
		if status := gjson.GetBytes(body, "base_resp.status_code"); status.Exists() && status.Int() != 0 {
			msg := strings.TrimSpace(gjson.GetBytes(body, "base_resp.status_msg").String())
			if msg == "" {
				msg = "unknown minimax quota error"
			}
			return nil, fmt.Errorf("minimax quota API error (%d): %s", status.Int(), msg)
		}
	}
	if account.GetAccountMode() == AccountModePayG {
		if err := snap.parseBalances(raw); err != nil {
			return nil, err
		}
	}
	snap.Limit = numberPointer(raw, "limit", "quota", "total")
	snap.ResetAt = timePointer(raw, "reset_at", "resetAt", "resets_at")
	snap.RateLimits = ParseCNProviderRateLimitHeaders(resp.Header)
	// Explicit URLs retain the existing generic JSON contract; official Coding
	// responses can also be returned by an operator-configured quota endpoint.
	if provider != "" {
		snap.Tiers = parseCNCodingTiers(provider, body)
	}
	if snap.Remaining == nil && snap.Limit == nil && snap.ResetAt == nil && len(snap.Tiers) == 0 && !snap.balanceInvalid && (snap.Available == nil || *snap.Available) {
		return nil, errors.New("quota response has no recognized fields")
	}
	if snap.ResetAt != nil {
		snap.ExpiresAt = snap.ResetAt
	}
	return snap, nil
}

func decodeCNQuotaSnapshot(raw any) *CNProviderQuotaSnapshot {
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var snapshot CNProviderQuotaSnapshot
	if err := json.Unmarshal(encoded, &snapshot); err != nil {
		return nil
	}
	return &snapshot
}

func sanitizeQuotaSource(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "configured"
	}
	return parsed.Scheme + "://" + parsed.Host + strings.TrimRight(parsed.EscapedPath(), "/")
}

// hasNonNumericField reports whether any listed key holds a non-null value that
// numberPointer cannot read as a number.
func hasNonNumericField(raw map[string]any, keys ...string) bool {
	for _, key := range keys {
		v, ok := raw[key]
		if !ok || v == nil {
			continue
		}
		return true
	}
	return false
}

func numberPointer(raw map[string]any, keys ...string) *float64 {
	for _, key := range keys {
		v, ok := raw[key]
		if !ok {
			continue
		}
		switch n := v.(type) {
		case float64:
			return &n
		case json.Number:
			x, err := n.Float64()
			if err == nil && !math.IsNaN(x) && !math.IsInf(x, 0) {
				return &x
			}
		case string:
			x, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
			if err == nil && !math.IsNaN(x) && !math.IsInf(x, 0) {
				return &x
			}
		}
	}
	return nil
}

func timePointer(raw map[string]any, keys ...string) *time.Time {
	for _, key := range keys {
		v, ok := raw[key]
		if !ok {
			continue
		}
		switch value := v.(type) {
		case string:
			if t, err := time.Parse(time.RFC3339, strings.TrimSpace(value)); err == nil {
				return &t
			}
		case float64:
			t := time.Unix(int64(value), 0)
			return &t
		}
	}
	return nil
}
