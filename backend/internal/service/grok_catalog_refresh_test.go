//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

// grokCatalogModelsUpstream answers /models requests itself and delegates
// billing and probe traffic to the existing hybrid fake.
type grokCatalogModelsUpstream struct {
	*grokHybridUpstream
	mu             sync.Mutex
	modelsRequests int
	modelsBody     string
	onModels       func()
	release        <-chan struct{}
	modelsStatus   int
	modelsErr      error
}

// DoWithTLS is the entry point for the manual sync path, so it must route
// /models requests the same way Do does.
func (u *grokCatalogModelsUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, conc int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, conc)
}

func (u *grokCatalogModelsUpstream) Do(req *http.Request, proxyURL string, accountID int64, conc int) (*http.Response, error) {
	if strings.HasSuffix(req.URL.Path, "/models") {
		u.mu.Lock()
		u.modelsRequests++
		hook := u.onModels
		release := u.release
		body := u.modelsBody
		modelErr := u.modelsErr
		u.mu.Unlock()
		if hook != nil {
			hook()
		}
		if release != nil {
			<-release
		}
		if modelErr != nil {
			return nil, modelErr
		}
		if body == "" {
			body = `{"data":[{"id":"grok-4"}]}`
		}
		if u.modelsStatus != 0 {
			return &http.Response{StatusCode: u.modelsStatus, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"error":"synthetic"}`))}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	return u.grokHybridUpstream.Do(req, proxyURL, accountID, conc)
}

func (u *grokCatalogModelsUpstream) modelsCount() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.modelsRequests
}

func newGrokCatalogRefreshFixture(t *testing.T, accountID int64) (*grokCatalogMemoryRepo, *grokCatalogModelsUpstream, *GrokQuotaService) {
	t.Helper()
	account := healthyGrokQuotaOAuthAccount(accountID)
	repo := newGrokCatalogMemoryRepo(account)
	upstream := &grokCatalogModelsUpstream{grokHybridUpstream: &grokHybridUpstream{}}
	svc := &GrokQuotaService{
		accountRepo:   repo,
		tokenProvider: NewGrokTokenProvider(repo, nil),
		httpUpstream:  upstream,
	}
	return repo, upstream, svc
}

func grokCatalogCASCount(repo *grokCatalogMemoryRepo) int {
	repo.mu.Lock()
	defer repo.mu.Unlock()
	return repo.casCalls
}

func grokCatalogRefreshAccount(t *testing.T, repo *grokCatalogMemoryRepo, id int64) *Account {
	t.Helper()
	account, err := repo.GetByID(context.Background(), id)
	require.NoError(t, err)
	return account
}

func TestGrokCatalogRefreshRunsOnlyFromMutableBilling(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 701)

	_, err := svc.QueryQuotaReadOnly(context.Background(), 701)
	require.NoError(t, err)
	require.Never(t, func() bool { return upstream.modelsCount() > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"read-only diagnostics must not refresh the catalog")

	account := grokCatalogRefreshAccount(t, repo, 701)
	_, err = svc.probeBatchBilling(context.Background(), account)
	require.NoError(t, err)
	require.Never(t, func() bool { return upstream.modelsCount() > 0 }, 300*time.Millisecond, 10*time.Millisecond,
		"batch billing must not refresh the catalog")

	_, err = svc.ProbeBilling(context.Background(), 701)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return upstream.modelsCount() == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		snap := parseGrokObservedModels(grokCatalogRefreshAccount(t, repo, 701).Extra)
		return snap != nil && snap.LastAttempt != nil && snap.LastAttempt.Status == grokCatalogStatusSuccess
	}, 5*time.Second, 10*time.Millisecond)
}

func TestGrokCatalogRefreshDedupesInFlightAccount(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 702)
	release := make(chan struct{})
	upstream.release = release
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})

	account := grokCatalogRefreshAccount(t, repo, 702)
	svc.scheduleGrokCatalogRefresh(account, "access-token", "")
	svc.scheduleGrokCatalogRefresh(account, "access-token", "")
	require.Eventually(t, func() bool { return upstream.modelsCount() == 1 }, 5*time.Second, 10*time.Millisecond)

	close(release)
	require.Eventually(t, func() bool { return grokCatalogCASCount(repo) == 1 }, 5*time.Second, 10*time.Millisecond)
	require.Never(t, func() bool { return upstream.modelsCount() > 1 }, 200*time.Millisecond, 10*time.Millisecond)
}

type grokCatalogReadFailureRepo struct {
	*grokCatalogMemoryRepo
	err error
}

func (r grokCatalogReadFailureRepo) GetByID(context.Context, int64) (*Account, error) {
	return nil, r.err
}

func TestGrokCatalogRefreshPersistenceLogKeepsOnlySafeMetadata(t *testing.T) {
	const accountID = 918273
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, accountID)
	account := grokCatalogRefreshAccount(t, repo, accountID)
	svc.accountRepo = grokCatalogReadFailureRepo{
		grokCatalogMemoryRepo: repo,
		err:                   errors.New("database transport to https://fixture-user:fixture-password@example.invalid/models?token=fixture-query-token"),
	}
	var log bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	require.Equal(t, "persist_failed", svc.refreshGrokCatalog(t.Context(), account, "fixture-access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	require.Zero(t, grokCatalogCASCount(repo))
	logged := log.String()
	require.Contains(t, logged, "grok_catalog_refresh_not_saved")
	require.Contains(t, logged, "account_id=918273")
	require.NotContains(t, logged, "fixture-user")
	require.NotContains(t, logged, "fixture-password")
	require.NotContains(t, logged, "fixture-query-token")
	require.NotContains(t, logged, "fixture-access-token")
	require.Contains(t, logged, "error_code=persistence")

	require.Equal(t, "cooldown", svc.refreshGrokCatalog(t.Context(), account, "fixture-access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
}

func TestGrokCatalogBackgroundTransportFailureKeepsOnlySafeMetadata(t *testing.T) {
	const accountID = 918274
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, accountID)
	account := grokCatalogRefreshAccount(t, repo, accountID)
	upstream.modelsErr = errors.New("fixture transport to https://fixture-user:fixture-password@example.invalid/models?token=fixture-query-token failed through https://proxy-user:proxy-password@proxy.invalid")

	logPath := filepath.Join(t.TempDir(), "catalog.log")
	log, err := os.Create(logPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = log.Close() })
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	svc.scheduleGrokCatalogRefresh(account, "fixture-access-token", "")
	var logOutput string
	require.Eventually(t, func() bool {
		data, err := os.ReadFile(logPath)
		logOutput = string(data)
		return err == nil && strings.Contains(logOutput, "grok_catalog_refresh_finished account_id=918274 outcome=failed")
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, 1, upstream.modelsCount())
	require.Equal(t, 1, grokCatalogCASCount(repo))

	snapshot := parseGrokObservedModels(grokCatalogRefreshAccount(t, repo, accountID).Extra)
	require.NotNil(t, snapshot)
	require.NotNil(t, snapshot.LastAttempt)
	require.Equal(t, grokCatalogStatusFailed, snapshot.LastAttempt.Status)
	require.Equal(t, "transport", snapshot.LastAttempt.ErrorCode)
	require.Empty(t, snapshot.Models)
	stored, err := json.Marshal(snapshot)
	require.NoError(t, err)
	for _, marker := range []string{"fixture-user", "fixture-password", "fixture-query-token", "proxy-user", "proxy-password", "fixture-access-token"} {
		require.NotContains(t, logOutput, marker)
		require.NotContains(t, string(stored), marker)
	}
}

func TestGrokCatalogRefreshFreshSnapshotSkipsFetch(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 703)
	account := grokCatalogRefreshAccount(t, repo, 703)

	// First refresh persists a real observation through the CAS path.
	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())

	// Second refresh, same scope, within 6h: no fetch and no write.
	account = grokCatalogRefreshAccount(t, repo, 703)
	require.Equal(t, "fresh", svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	require.Equal(t, 1, grokCatalogCASCount(repo))
}

func TestGrokCatalogRefreshDropsObservationWhenScopeChanged(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 704)
	account := grokCatalogRefreshAccount(t, repo, 704)
	upstream.onModels = func() {
		// Simulate an endpoint change while the fetch is in flight.
		repo.mu.Lock()
		defer repo.mu.Unlock()
		repo.account.Credentials["base_url"] = "https://us-east-1.api.x.ai/v1"
	}

	require.Equal(t, "scope_stale", svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	require.Equal(t, 0, repo.casCalls, "a stale-scope observation must never reach the CAS write")
	require.Nil(t, parseGrokObservedModels(repo.account.Extra))
}

func TestGrokCatalogRefreshPersistsCurrentScope(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 705)
	account := grokCatalogRefreshAccount(t, repo, 705)

	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	snap := parseGrokObservedModels(repo.account.Extra)
	require.NotNil(t, snap)
	require.Equal(t, []string{"grok-4"}, snap.Models)
	require.NotNil(t, snap.Scope)
	require.Equal(t, grokCatalogStatusSuccess, snap.LastAttempt.Status)
}

func TestGrokCatalogRefreshRetriesCASConflict(t *testing.T) {
	repo, _, svc := newGrokCatalogRefreshFixture(t, 706)
	repo.conflictsRemaining = 1
	account := grokCatalogRefreshAccount(t, repo, 706)

	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 2, repo.casCalls, "one conflicting CAS, then one applied CAS")
	require.NotNil(t, parseGrokObservedModels(repo.account.Extra))
}

func TestGrokCatalogManualSyncDoesNotScheduleBackgroundRefresh(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 707)
	manual := &AccountTestService{
		accountRepo:       repo,
		grokTokenProvider: NewGrokTokenProvider(repo, nil),
		httpUpstream:      upstream,
	}
	account := grokCatalogRefreshAccount(t, repo, 707)

	catalog, err := manual.SyncUpstreamModelCatalog(context.Background(), account)
	require.NoError(t, err)
	require.NotNil(t, catalog)
	require.Equal(t, 1, upstream.modelsCount(), "manual sync issues exactly one /models request")

	require.Never(t, func() bool { return upstream.modelsCount() > 1 }, 300*time.Millisecond, 10*time.Millisecond,
		"manual sync must not start a background catalog refresh")
	svc.catalogMu.Lock()
	defer svc.catalogMu.Unlock()
	require.Empty(t, svc.catalogInFlight)
}

// The endpoint changes after the snapshot is read and before the CAS. The
// guarded write must reject it, and the retry must see the new scope and stop.
func TestGrokCatalogRefreshGapEndpointChangeIsNotPersisted(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 708)
	account := grokCatalogRefreshAccount(t, repo, 708)
	repo.beforeCAS = func(current *Account) {
		current.Credentials["base_url"] = "https://us-east-1.api.x.ai/v1"
	}

	require.Equal(t, "scope_stale", svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	require.Equal(t, 1, repo.guardedCalls, "the conflicting write is attempted once, then the retry stops at the scope guard")
	require.Nil(t, parseGrokObservedModels(repo.account.Extra), "the old-scope observation must not be persisted")
}

// A conflict retry rereads and reruns the guard. The observation, including
// StartedAt, is fixed across attempts, so the applied snapshot keeps the
// attempt's original start time.
func TestGrokCatalogRefreshConflictRetryKeepsStartedAt(t *testing.T) {
	repo, _, svc := newGrokCatalogRefreshFixture(t, 710)
	repo.conflictsRemaining = 1
	account := grokCatalogRefreshAccount(t, repo, 710)
	var guardedSeen int
	repo.beforeCAS = func(*Account) { guardedSeen++ }

	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 2, repo.guardedCalls, "one conflicting guarded CAS, then one applied guarded CAS")
	require.Equal(t, 2, guardedSeen)
	snap := parseGrokObservedModels(repo.account.Extra)
	require.NotNil(t, snap)
	require.NotNil(t, snap.LastAttempt)
	require.Equal(t, grokCatalogStatusSuccess, snap.LastAttempt.Status)
}

// A failed fetch starts a cooldown keyed by account and scope, so an immediate
// repeat does not fetch again. A different endpoint is a different scope and
// fetches normally.
func TestGrokCatalogRefreshFailureCooldownIsScoped(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 709)
	upstream.modelsStatus = http.StatusInternalServerError
	account := grokCatalogRefreshAccount(t, repo, 709)

	require.Equal(t, grokCatalogStatusFailed, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount())

	account = grokCatalogRefreshAccount(t, repo, 709)
	require.Equal(t, "cooldown", svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 1, upstream.modelsCount(), "a failure must not cause an immediate repeat fetch for the same scope")

	upstream.modelsStatus = 0
	repo.mu.Lock()
	repo.account.Credentials["base_url"] = "https://us-east-1.api.x.ai/v1"
	repo.mu.Unlock()
	account = grokCatalogRefreshAccount(t, repo, 709)
	require.Equal(t, grokCatalogStatusSuccess, svc.refreshGrokCatalog(context.Background(), account, "access-token", ""))
	require.Equal(t, 2, upstream.modelsCount(), "a changed scope is not blocked by the old scope's cooldown")
}

func TestGrokCatalogRefreshPersistFailureStartsCooldown(t *testing.T) {
	repo, upstream, svc := newGrokCatalogRefreshFixture(t, 725)
	repo.conflictsRemaining = 3
	account := grokCatalogRefreshAccount(t, repo, 725)

	require.Equal(t, "persist_failed", svc.refreshGrokCatalog(t.Context(), account, "fixture-token", ""))
	require.Equal(t, 3, grokCatalogCASCount(repo))
	require.Nil(t, parseGrokObservedModels(grokCatalogRefreshAccount(t, repo, 725).Extra))

	require.Equal(t, "cooldown", svc.refreshGrokCatalog(t.Context(), account, "fixture-token", ""))
	require.Equal(t, 1, upstream.modelsCount())
	require.Equal(t, 3, grokCatalogCASCount(repo))
}
