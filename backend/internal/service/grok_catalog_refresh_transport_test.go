//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

// grokCatalogTransportRecorder records which transport entry point each
// request used. Billing must go through Do, catalog /models through DoWithTLS.
type grokCatalogTransportRecorder struct {
	*grokCatalogModelsUpstream
	mu          sync.Mutex
	doModels    int
	tlsModels   int
	tlsProfiles []*tlsfingerprint.Profile
	tlsRedirect []bool
	doBilling   int
}

func (u *grokCatalogTransportRecorder) Do(req *http.Request, proxyURL string, accountID int64, conc int) (*http.Response, error) {
	u.mu.Lock()
	if strings.HasSuffix(req.URL.Path, "/models") {
		u.doModels++
	} else {
		u.doBilling++
	}
	u.mu.Unlock()
	return u.grokCatalogModelsUpstream.Do(req, proxyURL, accountID, conc)
}

func (u *grokCatalogTransportRecorder) DoWithTLS(req *http.Request, proxyURL string, accountID int64, conc int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	u.mu.Lock()
	u.tlsModels++
	u.tlsProfiles = append(u.tlsProfiles, profile)
	u.tlsRedirect = append(u.tlsRedirect, HTTPUpstreamRedirectsDisabled(req.Context()))
	u.mu.Unlock()
	return u.grokCatalogModelsUpstream.Do(req, proxyURL, accountID, conc)
}

type grokCatalogDeadlineUpstream struct {
	*grokCatalogModelsUpstream
	requests map[int64]time.Duration
	canceled map[int64]error
	release  <-chan struct{}
}

func (u *grokCatalogDeadlineUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, conc int, profile *tlsfingerprint.Profile) (*http.Response, error) {
	deadline, ok := req.Context().Deadline()
	u.mu.Lock()
	u.requests[accountID] = -1
	if ok {
		u.requests[accountID] = time.Until(deadline)
	}
	u.mu.Unlock()
	select {
	case <-req.Context().Done():
		err := req.Context().Err()
		u.mu.Lock()
		u.canceled[accountID] = err
		u.mu.Unlock()
		return nil, err
	case <-u.release:
		return u.grokCatalogModelsUpstream.DoWithTLS(req, proxyURL, accountID, conc, profile)
	}
}

func TestGrokCatalogRefreshLimitsConcurrentRequestsAndReleasesOnTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		repo, models, svc := newGrokCatalogRefreshFixture(t, 724)
		release := make(chan struct{})
		defer close(release)
		upstream := &grokCatalogDeadlineUpstream{
			grokCatalogModelsUpstream: models,
			requests:                  make(map[int64]time.Duration),
			canceled:                  make(map[int64]error),
			release:                   release,
		}
		svc.httpUpstream = upstream
		first := healthyGrokQuotaOAuthAccount(722)
		second := healthyGrokQuotaOAuthAccount(723)
		third := grokCatalogRefreshAccount(t, repo, 724)

		svc.scheduleGrokCatalogRefresh(first, "fixture-token", "")
		synctest.Wait()
		svc.scheduleGrokCatalogRefresh(second, "fixture-token", "")
		synctest.Wait()
		svc.scheduleGrokCatalogRefresh(third, "fixture-token", "")
		synctest.Wait()
		require.Equal(t, map[int64]time.Duration{722: 15 * time.Second, 723: 15 * time.Second}, upstream.requests)

		time.Sleep(15 * time.Second)
		synctest.Wait()
		require.ErrorIs(t, upstream.canceled[722], context.DeadlineExceeded)
		require.ErrorIs(t, upstream.canceled[723], context.DeadlineExceeded)

		svc.scheduleGrokCatalogRefresh(third, "fixture-token", "")
		synctest.Wait()
		require.Equal(t, 15*time.Second, upstream.requests[724])
	})
}

func TestGrokCatalogRefreshRejectsProxySwapDuringFetch(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 711)
	proxyA := int64(1)
	proxyB := int64(2)
	repo.account.ProxyID = &proxyA
	account := grokCatalogRefreshAccount(t, repo, 711)
	upstream.onModels = func() {
		// The account moves to another proxy while the request is in flight.
		repo.mu.Lock()
		defer repo.mu.Unlock()
		repo.account.ProxyID = &proxyB
	}

	require.Equal(t, "scope_stale", svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	require.Equal(t, 0, repo.casCalls, "the snapshot proxy differs from the reread, so nothing is written")
	require.Nil(t, parseGrokObservedModels(repo.account.Extra))
}

func TestGrokCatalogScopeGuardFencesRequestSnapshotProxy(t *testing.T) {
	account := healthyGrokQuotaOAuthAccount(712)
	proxy := int64(7)
	account.ProxyID = &proxy
	// The eligibility check rejects a configured proxy ID without a loaded Proxy,
	// so the fixture must carry the proxy object as the reread would.
	account.Proxy = &Proxy{ID: proxy}
	svc := &GrokQuotaService{}
	modelsURL, err := grokOAuthCatalogModelsURL(account, svc.cfg)
	require.NoError(t, err)
	scope, err := NewGrokCatalogScope(account.ID, account.Type, modelsURL)
	require.NoError(t, err)
	requestProxy := int64(7)
	guard := svc.grokCatalogScopeGuard(account.ID, scope, &requestProxy)

	got, err := guard(account)
	require.NoError(t, err)
	require.NotNil(t, got.ProxyID)
	require.Equal(t, int64(7), *got.ProxyID)
	require.NotSame(t, &requestProxy, got.ProxyID, "the guard must copy the request proxy, not alias it")

	other := int64(8)
	account.ProxyID = &other
	_, err = guard(account)
	require.ErrorIs(t, err, errGrokCatalogScopeChanged)

	account.ProxyID = nil
	_, err = guard(account)
	require.ErrorIs(t, err, errGrokCatalogScopeChanged, "a proxy removed after the snapshot is also stale")

	noProxy := svc.grokCatalogScopeGuard(account.ID, scope, nil)
	got, err = noProxy(account)
	require.NoError(t, err)
	require.Nil(t, got.ProxyID)
}

func TestGrokCatalogRefreshForwardsTLSProfileAndRedirectRule(t *testing.T) {
	repo, _, svc := newGrokCatalogRefreshFixture(t, 713)
	upstream := &grokCatalogTransportRecorder{grokCatalogModelsUpstream: &grokCatalogModelsUpstream{grokHybridUpstream: &grokHybridUpstream{}}}
	svc.httpUpstream = upstream
	svc.tlsFPProfileService = &TLSFingerprintProfileService{}
	account := grokCatalogRefreshAccount(t, repo, 713)

	// ResolveTLSProfile only enables profiles for Anthropic OAuth accounts, so the
	// Grok account resolves to nil. The forwarding path must still call DoWithTLS
	// with that resolved value.
	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.tlsModels)
	require.Equal(t, 0, upstream.doModels, "catalog /models must not bypass the shared TLS transport")
	require.Equal(t, []bool{true}, upstream.tlsRedirect, "background /models keeps redirects disabled")
	require.Equal(t, svc.tlsFPProfileService.ResolveTLSProfile(account), upstream.tlsProfiles[0])
}

func TestGrokCatalogBillingKeepsDoTransport(t *testing.T) {
	repo, _, svc := newGrokCatalogRefreshFixture(t, 714)
	upstream := &grokCatalogTransportRecorder{grokCatalogModelsUpstream: &grokCatalogModelsUpstream{grokHybridUpstream: &grokHybridUpstream{}}}
	svc.httpUpstream = upstream
	svc.tlsFPProfileService = &TLSFingerprintProfileService{}
	account := grokCatalogRefreshAccount(t, repo, 714)

	_, err := svc.probeBatchBilling(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, 0, upstream.tlsModels, "billing must not use DoWithTLS")
	require.Positive(t, upstream.doBilling, "billing stays on Do")
}

// The built-in TLS profile resolves only for an Anthropic OAuth account with
// TLS fingerprinting enabled and no bound profile ID. That gives a non-nil
// profile without a DB, so the shared helper's forwarding can be checked.
func TestManualModelsRequestAndBackgroundShareTLSTransport(t *testing.T) {
	account := &Account{
		ID:          715,
		Platform:    PlatformAnthropic,
		Type:        AccountTypeOAuth,
		Status:      StatusActive,
		Schedulable: true,
		Concurrency: 3,
		Extra:       map[string]any{"enable_tls_fingerprint": true},
	}
	upstream := &grokCatalogTransportRecorder{grokCatalogModelsUpstream: &grokCatalogModelsUpstream{grokHybridUpstream: &grokHybridUpstream{}}}
	profiles := &TLSFingerprintProfileService{}
	req, err := http.NewRequest(http.MethodGet, "https://api.x.ai/v1/models", io.NopCloser(strings.NewReader("")))
	require.NoError(t, err)

	resp, err := doUpstreamModelsTransport(upstream, nil, req, "", account)
	require.NoError(t, err)
	_ = resp.Body.Close()
	resp, err = doUpstreamModelsTransport(upstream, profiles, req, "", account)
	require.NoError(t, err)
	_ = resp.Body.Close()

	require.Equal(t, 2, upstream.tlsModels)
	require.Nil(t, upstream.tlsProfiles[0], "no service means no profile, as before")
	require.NotNil(t, upstream.tlsProfiles[1], "an enabled account must forward its resolved profile")
	require.Equal(t, profiles.ResolveTLSProfile(account), upstream.tlsProfiles[1])
}
