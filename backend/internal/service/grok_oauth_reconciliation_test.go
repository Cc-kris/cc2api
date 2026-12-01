package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type grokReconcileRepo struct {
	AccountRepository

	mu                      sync.Mutex
	accounts                []Account
	requests                []OAuthRefreshPageOptions
	setErrorIDs             []int64
	updatedCredIDs          []int64
	setErrorMessage         []string
	getByIDOverrides        map[int64]Account
	pageOverride            *OAuthRefreshCandidatePage
	pageErr                 error
	nilPage                 bool
	reauthorizeOnCAS        bool
	reauthorizeOnRefreshCAS bool
	reauthorizeRefreshIDs   map[int64]bool
	conditionalCalls        int
}

func (r *grokReconcileRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if override, ok := r.getByIDOverrides[id]; ok {
		account := override
		return &account, nil
	}
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			account := r.accounts[i]
			return &account, nil
		}
	}
	return nil, ErrAccountNotFound
}

func (r *grokReconcileRepo) ListOAuthRefreshCandidatePage(_ context.Context, options OAuthRefreshPageOptions) (*OAuthRefreshCandidatePage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, options)
	if r.pageErr != nil {
		return nil, r.pageErr
	}
	if r.nilPage {
		return nil, nil
	}
	if r.pageOverride != nil {
		page := *r.pageOverride
		page.Accounts = append([]Account(nil), r.pageOverride.Accounts...)
		return &page, nil
	}
	accounts := append([]Account(nil), r.accounts...)
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].ID < accounts[j].ID })
	page := make([]Account, 0, options.Limit)
	for _, account := range accounts {
		if account.ID <= options.AfterID {
			continue
		}
		platformAllowed := false
		for _, platform := range options.Platforms {
			if account.Platform == platform {
				platformAllowed = true
				break
			}
		}
		if !platformAllowed || options.ActiveOnly && account.Status != StatusActive {
			continue
		}
		if options.IncludeSetupToken {
			if account.Type != AccountTypeOAuth && account.Type != AccountTypeSetupToken {
				continue
			}
		} else if account.Type != AccountTypeOAuth {
			continue
		}
		if options.RequireRefreshToken && strings.TrimSpace(account.GetGrokRefreshToken()) == "" {
			continue
		}
		page = append(page, account)
		if len(page) == options.Limit {
			break
		}
	}
	result := &OAuthRefreshCandidatePage{Accounts: page, HasMore: len(page) == options.Limit}
	if len(page) > 0 {
		result.NextAfterID = page[len(page)-1].ID
	}
	return result, nil
}

func (r *grokReconcileRepo) UpdateCredentials(_ context.Context, id int64, credentials map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.updatedCredIDs = append(r.updatedCredIDs, id)
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			r.accounts[i].Credentials = MergeCredentials(r.accounts[i].Credentials, credentials)
		}
	}
	return nil
}

func (r *grokReconcileRepo) SetError(_ context.Context, id int64, message string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setErrorIDs = append(r.setErrorIDs, id)
	r.setErrorMessage = append(r.setErrorMessage, message)
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			r.accounts[i].Status = StatusError
			r.accounts[i].Schedulable = false
			r.accounts[i].ErrorMessage = message
		}
	}
	return nil
}

func (r *grokReconcileRepo) SetGrokOAuthErrorIfCredentialsUnchanged(
	_ context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	message string,
) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conditionalCalls++
	for i := range r.accounts {
		account := &r.accounts[i]
		if account.ID != id {
			continue
		}
		if r.reauthorizeOnCAS {
			r.reauthorizeOnCAS = false
			account.Credentials = map[string]any{
				"access_token":   "fresh-access",
				"refresh_token":  "fresh-refresh",
				"expires_at":     time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339),
				"_token_version": int64(2),
			}
		}
		if account.Platform != PlatformGrok || account.Type != AccountTypeOAuth || account.Status != StatusActive ||
			strings.TrimSpace(account.GetGrokRefreshToken()) != "" || !reflect.DeepEqual(account.Credentials, expectedCredentials) || !grokCredentialProxyIDsEqual(account.ProxyID, expectedProxyID) {
			return false, nil
		}
		r.setErrorIDs = append(r.setErrorIDs, id)
		r.setErrorMessage = append(r.setErrorMessage, message)
		account.Status = StatusError
		account.Schedulable = false
		account.ErrorMessage = message
		return true, nil
	}
	return false, nil
}

func (r *grokReconcileRepo) SetGrokOAuthRefreshErrorIfCredentialsUnchanged(
	_ context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	message string,
) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.accounts {
		account := &r.accounts[i]
		if account.ID != id {
			continue
		}
		if r.reauthorizeRefreshIDs[id] {
			delete(r.reauthorizeRefreshIDs, id)
			account.Credentials = map[string]any{
				"access_token":   "fresh-access",
				"refresh_token":  "fresh-refresh",
				"expires_at":     time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339),
				"_token_version": int64(3),
			}
		}
		if r.reauthorizeOnRefreshCAS {
			r.reauthorizeOnRefreshCAS = false
			account.Credentials = map[string]any{
				"access_token":   "fresh-access",
				"refresh_token":  "fresh-refresh",
				"expires_at":     time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339),
				"_token_version": int64(3),
			}
		}
		if account.Platform != PlatformGrok || account.Type != AccountTypeOAuth || account.Status != StatusActive ||
			!reflect.DeepEqual(account.ProxyID, expectedProxyID) ||
			!reflect.DeepEqual(account.Credentials, expectedCredentials) {
			return false, nil
		}
		r.setErrorIDs = append(r.setErrorIDs, id)
		r.setErrorMessage = append(r.setErrorMessage, message)
		account.Status = StatusError
		account.Schedulable = false
		account.ErrorMessage = message
		return true, nil
	}
	return false, nil
}

func (r *grokReconcileRepo) SetGrokOAuthRefreshTempUnschedulableIfCredentialsUnchanged(
	_ context.Context,
	id int64,
	expectedCredentials map[string]any,
	expectedProxyID *int64,
	until time.Time,
	reason string,
) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.accounts {
		account := &r.accounts[i]
		if account.ID != id {
			continue
		}
		if account.Platform != PlatformGrok || account.Type != AccountTypeOAuth || account.Status != StatusActive ||
			!reflect.DeepEqual(account.ProxyID, expectedProxyID) ||
			!reflect.DeepEqual(account.Credentials, expectedCredentials) {
			return false, nil
		}
		account.TempUnschedulableUntil = &until
		account.TempUnschedulableReason = reason
		return true, nil
	}
	return false, nil
}

func (r *grokReconcileRepo) snapshot() ([]OAuthRefreshPageOptions, []int64, []int64, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]OAuthRefreshPageOptions(nil), r.requests...), append([]int64(nil), r.setErrorIDs...), append([]int64(nil), r.updatedCredIDs...), append([]string(nil), r.setErrorMessage...)
}

type reconcileInvalidator struct {
	mu  sync.Mutex
	ids []int64
	err error
}

type reconcileRuntimeBlocker struct {
	mu      sync.Mutex
	blocked []int64
	cleared []int64
}

func (b *reconcileRuntimeBlocker) BlockAccountScheduling(account *Account, _ time.Time, _ string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if account != nil {
		b.blocked = append(b.blocked, account.ID)
	}
}

func (b *reconcileRuntimeBlocker) ClearAccountSchedulingBlock(accountID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cleared = append(b.cleared, accountID)
}

func (b *reconcileRuntimeBlocker) snapshot() (blocked, cleared []int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]int64(nil), b.blocked...), append([]int64(nil), b.cleared...)
}

func (i *reconcileInvalidator) InvalidateToken(_ context.Context, account *Account) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.ids = append(i.ids, account.ID)
	return i.err
}

func (i *reconcileInvalidator) count() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.ids)
}

func newGrokReconcileService(repo *grokReconcileRepo, refresher OAuthRefreshExecutor, invalidator TokenCacheInvalidator) *TokenRefreshService {
	return &TokenRefreshService{
		accountRepo:      repo,
		candidatePager:   repo,
		cacheInvalidator: invalidator,
		registrations: []tokenRefreshRegistration{{
			platform:  PlatformGrok,
			refresher: refresher,
			executor:  refresher,
		}},
		refreshPolicy: DefaultBackgroundRefreshPolicy(),
		cfg: &config.TokenRefreshConfig{
			MaxRetries:               1,
			CandidatePageSize:        50,
			ProviderConcurrency:      2,
			ProviderQPS:              100,
			ProviderFailureThreshold: 3,
			AttemptTimeoutSeconds:    1,
		},
	}
}

func grokReconcileFixtures() []Account {
	now := time.Now().UTC()
	return []Account{
		{
			ID:          1,
			Platform:    PlatformGrok,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"access_token": "access-secret"},
		},
		{
			ID:          2,
			Platform:    PlatformGrok,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"refresh_token": "refresh-secret", "expires_at": now.Add(10 * time.Minute).Format(time.RFC3339)},
		},
		{
			ID:          3,
			Platform:    PlatformGrok,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"access_token": "access-secret", "refresh_token": "refresh-secret", "expires_at": now.Add(30 * time.Minute).Format(time.RFC3339)},
		},
		{
			ID:          4,
			Platform:    PlatformGrok,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"access_token": "access-secret", "refresh_token": "refresh-secret", "expires_at": now.Add(4 * time.Hour).Format(time.RFC3339)},
		},
		{
			ID:          5,
			Platform:    PlatformGrok,
			Type:        AccountTypeAPIKey,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"api_key": "api-key-secret"},
		},
	}
}

func TestTokenRefreshService_ReconcileGrokOAuthDefaultsToDryRunAndSanitizedPlan(t *testing.T) {
	repo := &grokReconcileRepo{accounts: grokReconcileFixtures()}
	refresher := &poolHealthRefresher{}
	svc := newGrokReconcileService(repo, refresher, nil)

	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{})

	require.NoError(t, err)
	require.True(t, result.DryRun)
	require.Equal(t, 4, result.Scanned, "Grok API-key rows must not enter the OAuth reconciliation page")
	require.Equal(t, 3, result.Actionable)
	require.Equal(t, 1, result.WouldBlock)
	require.Equal(t, 2, result.WouldRefresh)
	require.Zero(t, result.Blocked)
	require.Zero(t, result.Refreshed)
	require.Zero(t, refresher.calls.Load())
	_, setErrorIDs, updatedIDs, _ := repo.snapshot()
	require.Empty(t, setErrorIDs)
	require.Empty(t, updatedIDs)

	payload, err := json.Marshal(result)
	require.NoError(t, err)
	text := string(payload)
	require.NotContains(t, text, "access-secret")
	require.NotContains(t, text, "refresh-secret")
	require.NotContains(t, text, "api-key-secret")
	require.NotContains(t, text, `"credentials":`)
}

func TestGrokTokenRefresher_NeedsRefreshWhenAccessTokenMissingDespiteFarFutureExpiry(t *testing.T) {
	refresher := NewGrokTokenRefresher(nil)
	account := grokPoolAccount(99)
	delete(account.Credentials, "access_token")
	account.Credentials["expires_at"] = time.Now().UTC().Add(12 * time.Hour).Format(time.RFC3339)

	require.True(t, refresher.NeedsRefresh(&account, time.Hour))
}

func TestTokenRefreshService_ReconcileGrokOAuthApplyIsIdempotent(t *testing.T) {
	repo := &grokReconcileRepo{accounts: grokReconcileFixtures()}
	invalidator := &reconcileInvalidator{}
	refresher := &poolHealthRefresher{newCredentials: map[string]any{
		"access_token":  "rotated-access-secret",
		"refresh_token": "rotated-refresh-secret",
		"expires_at":    time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339),
	}}
	svc := newGrokReconcileService(repo, refresher, invalidator)

	first, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, Limit: 50})
	require.NoError(t, err)
	require.False(t, first.DryRun)
	require.Equal(t, 1, first.Blocked)
	require.Equal(t, 2, first.Refreshed)
	require.Zero(t, first.Failed)
	requests, setErrorIDs, updatedIDs, messages := repo.snapshot()
	require.Equal(t, []int64{1}, setErrorIDs)
	sort.Slice(updatedIDs, func(i, j int) bool { return updatedIDs[i] < updatedIDs[j] })
	require.Equal(t, []int64{2, 3}, updatedIDs)
	require.Len(t, messages, 1)
	require.NotContains(t, messages[0], "secret")
	require.False(t, requests[0].RequireRefreshToken, "structurally invalid rows must remain discoverable")
	require.False(t, requests[0].IncludeSetupToken)
	require.Equal(t, 3, invalidator.count(), "block and refresh actions must invalidate token cache state")

	second, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, Limit: 50})
	require.NoError(t, err)
	require.Zero(t, second.Actionable)
	require.Equal(t, int64(2), refresher.calls.Load(), "already refreshed rows must not be refreshed again")
	_, setErrorIDs, updatedIDs, _ = repo.snapshot()
	require.Equal(t, []int64{1}, setErrorIDs, "already blocked invalid rows must not transition twice")
	require.Len(t, updatedIDs, 2)
}

func TestTokenRefreshService_ReconcileGrokOAuthCursorResumesWithoutDuplicates(t *testing.T) {
	fixtures := grokReconcileFixtures()[:3]
	repo := &grokReconcileRepo{accounts: fixtures}
	svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

	first, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: 2})
	require.NoError(t, err)
	require.True(t, first.HasMore)
	require.Equal(t, int64(2), first.NextAfterID)
	require.Len(t, first.Items, 2)

	second, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{AfterID: first.NextAfterID, Limit: 2})
	require.NoError(t, err)
	require.False(t, second.HasMore)
	require.Zero(t, second.NextAfterID)
	require.Len(t, second.Items, 1)
	require.NotEqual(t, first.Items[0].AccountID, second.Items[0].AccountID)
	require.NotEqual(t, first.Items[1].AccountID, second.Items[0].AccountID)
}

func TestTokenRefreshService_ReconcileGrokOAuthCursorUsesRawPageAfterHydrationGap(t *testing.T) {
	account := grokReconcileFixtures()[0]
	repo := &grokReconcileRepo{pageOverride: &OAuthRefreshCandidatePage{
		Accounts:    []Account{account},
		NextAfterID: account.ID + 1,
		HasMore:     true,
	}}
	svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: 2})

	require.NoError(t, err)
	require.True(t, result.HasMore)
	require.Equal(t, account.ID+1, result.NextAfterID,
		"cursor must advance past a raw selected ID that disappeared during hydration")
}

func TestTokenRefreshService_ReconcileGrokOAuthRejectsConflictingApplyMode(t *testing.T) {
	svc := newGrokReconcileService(&grokReconcileRepo{}, &poolHealthRefresher{}, nil)

	_, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, DryRun: true})

	require.ErrorIs(t, err, ErrGrokOAuthReconcileMode)
}

func TestTokenRefreshService_ReconcileGrokOAuthSkipsStaleBlockAfterConcurrentReauthorization(t *testing.T) {
	stale := grokReconcileFixtures()[0]
	latest := stale
	latest.Credentials = map[string]any{
		"access_token":  "fresh-access",
		"refresh_token": "fresh-refresh",
		"expires_at":    time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339),
	}
	repo := &grokReconcileRepo{
		accounts:         []Account{stale},
		getByIDOverrides: map[int64]Account{stale.ID: latest},
	}
	svc := newGrokReconcileService(repo, &poolHealthRefresher{}, &reconcileInvalidator{})

	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, Limit: 50})

	require.NoError(t, err)
	require.Zero(t, result.Blocked)
	require.Equal(t, 1, result.Skipped)
	require.Equal(t, GrokOAuthReconcileOutcomeSkipped, result.Items[0].Outcome)
	_, setErrorIDs, _, _ := repo.snapshot()
	require.Empty(t, setErrorIDs, "a concurrently reauthorized account must not be disabled from stale page state")
}

func TestTokenRefreshService_ReconcileGrokOAuthDoesNotRuntimeBlockWhenReauthorizationWinsConditionalMutation(t *testing.T) {
	account := grokReconcileFixtures()[0]
	account.Credentials["_token_version"] = int64(1)
	repo := &grokReconcileRepo{
		accounts:         []Account{account},
		reauthorizeOnCAS: true,
	}
	invalidator := &reconcileInvalidator{}
	blocker := &reconcileRuntimeBlocker{}
	svc := newGrokReconcileService(repo, &poolHealthRefresher{}, invalidator)
	svc.SetAccountRuntimeBlocker(blocker)

	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, Limit: 50})

	require.NoError(t, err)
	require.Zero(t, result.Blocked)
	require.Equal(t, 1, result.Skipped)
	require.Equal(t, GrokOAuthReconcileOutcomeSkipped, result.Items[0].Outcome)
	require.Zero(t, invalidator.count(), "a lost compare-and-set race must not invalidate fresh credentials")
	_, setErrorIDs, _, _ := repo.snapshot()
	require.Empty(t, setErrorIDs)
	require.Equal(t, 1, repo.conditionalCalls)
	blocked, cleared := blocker.snapshot()
	require.Empty(t, blocked, "a lost compare-and-set race must never install a runtime block")
	require.Empty(t, cleared, "reconciliation must not clear a block it does not own")

	latest, getErr := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, getErr)
	require.Equal(t, StatusActive, latest.Status)
	require.True(t, latest.Schedulable)
	require.Equal(t, "fresh-refresh", latest.GetGrokRefreshToken())
}

func TestTokenRefreshService_ReconcileGrokOAuthReportsPermanentRefreshMutationAsBlocked(t *testing.T) {
	account := grokReconcileFixtures()[2]
	repo := &grokReconcileRepo{accounts: []Account{account}}
	refresher := &poolHealthRefresher{err: errors.New(`GROK_OAUTH_ENTITLEMENT_DENIED: subscription required`)}
	svc := newGrokReconcileService(repo, refresher, &reconcileInvalidator{})

	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, Limit: 50})

	require.NoError(t, err)
	require.Equal(t, 1, result.Blocked)
	require.Zero(t, result.Failed)
	require.Zero(t, result.Partial)
	require.Equal(t, GrokOAuthReconcileActionBlock, result.Items[0].Action)
	require.Equal(t, GrokOAuthReconcileReasonCredentialRejected, result.Items[0].Reason)
	require.Equal(t, GrokOAuthReconcileOutcomeApplied, result.Items[0].Outcome)
	_, setErrorIDs, _, _ := repo.snapshot()
	require.Equal(t, []int64{account.ID}, setErrorIDs)
}

func TestTokenRefreshService_ReconcileGrokOAuthReportsConcurrentRefreshReauthorizationAsSkipped(t *testing.T) {
	account := grokReconcileFixtures()[2]
	repo := &grokReconcileRepo{
		accounts:                []Account{account},
		reauthorizeOnRefreshCAS: true,
	}
	invalidator := &reconcileInvalidator{}
	refresher := &poolHealthRefresher{err: errors.New("invalid_grant: revoked")}
	svc := newGrokReconcileService(repo, refresher, invalidator)

	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, Limit: 50})

	require.NoError(t, err)
	require.Equal(t, 1, result.Skipped)
	require.Zero(t, result.Failed)
	require.Zero(t, result.Blocked)
	require.Equal(t, GrokOAuthReconcileOutcomeSkipped, result.Items[0].Outcome)
	require.Zero(t, invalidator.count())
	_, setErrorIDs, _, _ := repo.snapshot()
	require.Empty(t, setErrorIDs)
	latest, getErr := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, getErr)
	require.Equal(t, StatusActive, latest.Status)
	require.Equal(t, "fresh-refresh", latest.GetGrokRefreshToken())
}

func TestTokenRefreshService_ReconcileGrokOAuthReportsDurableRefreshWithCacheFailureAsPartial(t *testing.T) {
	account := grokReconcileFixtures()[2]
	repo := &grokReconcileRepo{accounts: []Account{account}}
	refresher := &poolHealthRefresher{newCredentials: map[string]any{
		"access_token": "fixture-next", "refresh_token": "fixture-refresh",
		"expires_at": time.Now().UTC().Add(4 * time.Hour).Format(time.RFC3339),
	}}
	svc := newGrokReconcileService(repo, refresher, &reconcileInvalidator{err: errors.New("fixture cache unavailable")})
	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true})
	require.NoError(t, err)
	require.Equal(t, 1, result.Refreshed)
	require.Equal(t, 1, result.Partial)
	require.Zero(t, result.Failed)
	require.Equal(t, GrokOAuthReconcileOutcomePartial, result.Items[0].Outcome)
	require.Equal(t, int64(1), refresher.calls.Load())
	latest, err := repo.GetByID(context.Background(), account.ID)
	require.NoError(t, err)
	require.Equal(t, "fixture-next", latest.GetGrokAccessToken())
}

func TestTokenRefreshService_ReconcileGrokOAuthReportsInvalidationFailureAsPartial(t *testing.T) {
	account := grokReconcileFixtures()[0]
	repo := &grokReconcileRepo{accounts: []Account{account}}
	svc := newGrokReconcileService(repo, &poolHealthRefresher{}, &reconcileInvalidator{err: errors.New("cache unavailable")})

	result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, Limit: 50})

	require.NoError(t, err)
	require.Equal(t, 1, result.Blocked)
	require.Equal(t, 1, result.Partial)
	require.Zero(t, result.Failed)
	require.Equal(t, GrokOAuthReconcileOutcomePartial, result.Items[0].Outcome)
}

// reconcilePerAccountRefresher drives per-account refresh outcomes so one page
// walk can mix rotated, rejected, and concurrently reauthorized rows.
type reconcilePerAccountRefresher struct {
	mu             sync.Mutex
	errs           map[int64]error
	newCredentials map[string]any
	calls          []int64
}

func (r *reconcilePerAccountRefresher) CanRefresh(account *Account) bool {
	return account != nil && account.Platform == PlatformGrok && account.Type == AccountTypeOAuth
}

func (r *reconcilePerAccountRefresher) NeedsRefresh(*Account, time.Duration) bool { return true }

func (r *reconcilePerAccountRefresher) CacheKey(account *Account) string {
	return fmt.Sprintf("reconcile-per-account:%d", account.ID)
}

func (r *reconcilePerAccountRefresher) Refresh(_ context.Context, account *Account) (map[string]any, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, account.ID)
	if err := r.errs[account.ID]; err != nil {
		return nil, err
	}
	credentials := make(map[string]any, len(r.newCredentials))
	for key, value := range r.newCredentials {
		credentials[key] = value
	}
	return credentials, nil
}

func (r *reconcilePerAccountRefresher) snapshotCalls() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]int64(nil), r.calls...)
}

// grokReconcilePagedFixtures carries all six reconciliation reasons across
// several pages: missing refresh token (block), missing access token, near
// expiry, missing expiry, invalid expiry, and one healthy row.
func grokReconcilePagedFixtures() []Account {
	now := time.Now().UTC()
	account := func(id int64, credentials map[string]any) Account {
		return Account{
			ID:          id,
			Platform:    PlatformGrok,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: credentials,
		}
	}
	return []Account{
		account(1, map[string]any{"access_token": "access-secret"}),
		account(2, map[string]any{"refresh_token": "refresh-secret", "expires_at": now.Add(30 * time.Minute).Format(time.RFC3339)}),
		account(3, map[string]any{"access_token": "access-secret", "refresh_token": "refresh-secret", "expires_at": now.Add(30 * time.Minute).Format(time.RFC3339)}),
		account(4, map[string]any{"access_token": "access-secret", "refresh_token": "refresh-secret", "expires_at": now.Add(4 * time.Hour).Format(time.RFC3339)}),
		account(5, map[string]any{"access_token": "access-secret", "refresh_token": "refresh-secret"}),
		account(6, map[string]any{"access_token": "access-secret", "refresh_token": "refresh-secret", "expires_at": "not-a-timestamp"}),
		account(7, map[string]any{"access_token": "access-secret", "refresh_token": "refresh-secret", "expires_at": now.Add(45 * time.Minute).Format(time.RFC3339)}),
	}
}

func TestTokenRefreshService_ReconcileGrokOAuthPageAndWindowLimits(t *testing.T) {
	t.Run("default page size is 50", func(t *testing.T) {
		repo := &grokReconcileRepo{accounts: grokReconcilePagedFixtures()}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		_, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{})

		require.NoError(t, err)
		requests, _, _, _ := repo.snapshot()
		require.Len(t, requests, 1)
		require.Equal(t, 50, requests[0].Limit)
		require.Equal(t, defaultGrokOAuthReconcilePageSize, requests[0].Limit)
	})

	t.Run("maximum page size 500 is accepted", func(t *testing.T) {
		repo := &grokReconcileRepo{accounts: grokReconcilePagedFixtures()}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: maxGrokOAuthReconcilePageSize})

		require.NoError(t, err)
		require.Equal(t, 7, result.Scanned)
		requests, _, _, _ := repo.snapshot()
		require.Len(t, requests, 1)
		require.Equal(t, maxGrokOAuthReconcilePageSize, requests[0].Limit)
		require.Equal(t, 500, requests[0].Limit)
	})

	t.Run("maximum refresh window 24h is accepted", func(t *testing.T) {
		now := time.Now().UTC()
		account := Account{
			ID: 21, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true,
			Credentials: map[string]any{
				"access_token": "access-secret", "refresh_token": "refresh-secret",
				"expires_at": now.Add(5 * time.Hour).Format(time.RFC3339),
			},
		}
		repo := &grokReconcileRepo{accounts: []Account{account}}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		defaultWindow, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{})
		require.NoError(t, err)
		require.Zero(t, defaultWindow.Actionable, "a 5h expiry stays outside the default 1h window")

		maximumWindow, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{RefreshWindow: maxGrokOAuthReconcileWindow})
		require.NoError(t, err)
		require.Equal(t, 1, maximumWindow.Actionable)
		require.Equal(t, GrokOAuthReconcileReasonNearExpiry, maximumWindow.Items[0].Reason)
	})

	t.Run("refresh window below skew is clamped to one hour", func(t *testing.T) {
		repo := &grokReconcileRepo{accounts: []Account{grokReconcileFixtures()[2]}}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{RefreshWindow: time.Minute})

		require.NoError(t, err)
		require.Equal(t, 1, result.Actionable, "a sub-skew window must not hide rows expiring within the skew")
		require.Equal(t, GrokOAuthReconcileReasonNearExpiry, result.Items[0].Reason)
	})

	for _, testCase := range []struct {
		name  string
		input GrokOAuthReconcileInput
		want  error
	}{
		{name: "page size above maximum", input: GrokOAuthReconcileInput{Limit: maxGrokOAuthReconcilePageSize + 1}, want: ErrGrokOAuthReconcileLimit},
		{name: "negative page size", input: GrokOAuthReconcileInput{Limit: -1}, want: ErrGrokOAuthReconcileLimit},
		{name: "negative cursor", input: GrokOAuthReconcileInput{AfterID: -1}, want: ErrGrokOAuthReconcileCursor},
		{name: "window above maximum", input: GrokOAuthReconcileInput{RefreshWindow: maxGrokOAuthReconcileWindow + time.Second}, want: ErrGrokOAuthReconcileWindow},
		{name: "negative window", input: GrokOAuthReconcileInput{RefreshWindow: -time.Second}, want: ErrGrokOAuthReconcileWindow},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			repo := &grokReconcileRepo{accounts: grokReconcilePagedFixtures()}
			svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

			result, err := svc.ReconcileGrokOAuth(context.Background(), testCase.input)

			require.ErrorIs(t, err, testCase.want)
			require.Nil(t, result)
			requests, setErrorIDs, updatedIDs, _ := repo.snapshot()
			require.Empty(t, requests, "invalid input must not reach the repository pager")
			require.Empty(t, setErrorIDs)
			require.Empty(t, updatedIDs)
		})
	}
}

func TestTokenRefreshService_ReconcileGrokOAuthRejectsInvalidPagerPages(t *testing.T) {
	t.Run("non-increasing account ids", func(t *testing.T) {
		repo := &grokReconcileRepo{pageOverride: &OAuthRefreshCandidatePage{Accounts: []Account{
			{ID: 9, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive},
			{ID: 4, Platform: PlatformGrok, Type: AccountTypeOAuth, Status: StatusActive},
		}}}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		_, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: 2})

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid cursor page")
	})

	t.Run("duplicate account ids", func(t *testing.T) {
		account := grokReconcileFixtures()[0]
		repo := &grokReconcileRepo{pageOverride: &OAuthRefreshCandidatePage{Accounts: []Account{account, account}}}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		_, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: 2})

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid cursor page")
	})

	t.Run("has_more without advancing cursor", func(t *testing.T) {
		account := grokReconcileFixtures()[0]
		repo := &grokReconcileRepo{pageOverride: &OAuthRefreshCandidatePage{
			Accounts:    []Account{account},
			HasMore:     true,
			NextAfterID: 0,
		}}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		_, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: 2})

		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid cursor metadata")
	})

	t.Run("repository returns a nil page", func(t *testing.T) {
		repo := &grokReconcileRepo{nilPage: true}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		_, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: 2})

		require.Error(t, err)
		require.Contains(t, err.Error(), "nil cursor page")
	})

	t.Run("pager error reaches the caller unchanged", func(t *testing.T) {
		pagerErr := errors.New("fixture pager unavailable")
		repo := &grokReconcileRepo{pageErr: pagerErr}
		svc := newGrokReconcileService(repo, &poolHealthRefresher{}, nil)

		_, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Limit: 2})

		require.ErrorIs(t, err, pagerErr)
	})
}

func TestTokenRefreshService_ReconcileGrokOAuthMultiPageDryRunIsSideEffectFree(t *testing.T) {
	repo := &grokReconcileRepo{accounts: grokReconcilePagedFixtures()}
	refresher := &poolHealthRefresher{}
	invalidator := &reconcileInvalidator{}
	svc := newGrokReconcileService(repo, refresher, invalidator)

	var afterID int64
	var pages int
	var scanned, actionable, wouldBlock, wouldRefresh, skipped int
	seen := make(map[int64]struct{})
	cursorChain := make([]int64, 0, 4)
	for {
		result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{AfterID: afterID, Limit: 2})
		require.NoError(t, err)
		require.True(t, result.DryRun)
		require.Zero(t, result.Blocked+result.Refreshed+result.Failed+result.Partial)
		require.Equal(t, result.Actionable, result.WouldBlock+result.WouldRefresh)
		pages++
		scanned += result.Scanned
		actionable += result.Actionable
		wouldBlock += result.WouldBlock
		wouldRefresh += result.WouldRefresh
		skipped += result.Skipped
		for _, item := range result.Items {
			_, duplicated := seen[item.AccountID]
			require.False(t, duplicated, "multi-page dry-run must not repeat account ids across pages")
			seen[item.AccountID] = struct{}{}
			require.Equal(t, GrokOAuthReconcileOutcomePlanned, item.Outcome)
		}
		require.Less(t, pages, 10, "cursor walk must terminate")
		if !result.HasMore {
			require.Zero(t, result.NextAfterID)
			break
		}
		require.Greater(t, result.NextAfterID, afterID)
		afterID = result.NextAfterID
		cursorChain = append(cursorChain, result.NextAfterID)
	}

	require.Equal(t, 4, pages)
	require.Equal(t, []int64{2, 4, 6}, cursorChain)
	require.Equal(t, 7, scanned)
	require.Equal(t, 6, actionable)
	require.Equal(t, 1, wouldBlock)
	require.Equal(t, 5, wouldRefresh)
	require.Equal(t, 1, skipped)
	require.Len(t, seen, 6)

	requests, setErrorIDs, updatedIDs, _ := repo.snapshot()
	require.Len(t, requests, 4)
	for index, request := range requests {
		require.Equal(t, []string{PlatformGrok}, request.Platforms)
		require.True(t, request.ActiveOnly)
		require.False(t, request.IncludeSetupToken)
		require.False(t, request.RequireRefreshToken)
		require.Equal(t, 2, request.Limit)
		expectedAfterID := int64(0)
		if index > 0 {
			expectedAfterID = requests[index-1].AfterID + 2
		}
		require.Equal(t, expectedAfterID, request.AfterID)
	}
	require.Empty(t, setErrorIDs, "dry-run must not mutate account status")
	require.Empty(t, updatedIDs, "dry-run must not persist credentials")
	require.Zero(t, refresher.calls.Load(), "dry-run must not call the provider refresher")
	require.Zero(t, invalidator.count(), "dry-run must not invalidate token cache entries")
}

func TestTokenRefreshService_ReconcileGrokOAuthMultiPageApplyPreservesConcurrentReauthorization(t *testing.T) {
	now := time.Now().UTC()
	accounts := make([]Account, 0, 3)
	for _, id := range []int64{11, 12, 13} {
		accounts = append(accounts, Account{
			ID:          id,
			Platform:    PlatformGrok,
			Type:        AccountTypeOAuth,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{
				"access_token":  "access-secret",
				"refresh_token": "refresh-secret",
				"expires_at":    now.Add(30 * time.Minute).Format(time.RFC3339),
			},
		})
	}
	repo := &grokReconcileRepo{
		accounts:              accounts,
		reauthorizeRefreshIDs: map[int64]bool{12: true},
	}
	refresher := &reconcilePerAccountRefresher{
		errs: map[int64]error{12: errors.New("invalid_grant: revoked")},
		newCredentials: map[string]any{
			"access_token":  "rotated-access-secret",
			"refresh_token": "rotated-refresh-secret",
			"expires_at":    now.Add(4 * time.Hour).Format(time.RFC3339),
		},
	}
	invalidator := &reconcileInvalidator{}
	svc := newGrokReconcileService(repo, refresher, invalidator)

	var afterID int64
	var refreshed, skipped, failed int
	items := make([]GrokOAuthReconcileItem, 0, 3)
	for pages := 0; pages < 10; pages++ {
		result, err := svc.ReconcileGrokOAuth(context.Background(), GrokOAuthReconcileInput{Apply: true, AfterID: afterID, Limit: 1})
		require.NoError(t, err)
		require.False(t, result.DryRun)
		refreshed += result.Refreshed
		skipped += result.Skipped
		failed += result.Failed
		items = append(items, result.Items...)
		if !result.HasMore {
			break
		}
		require.Greater(t, result.NextAfterID, afterID)
		afterID = result.NextAfterID
	}

	require.Equal(t, 2, refreshed)
	require.Equal(t, 1, skipped)
	require.Zero(t, failed)
	require.Len(t, items, 3)
	outcomes := make(map[int64]string, 3)
	for _, item := range items {
		outcomes[item.AccountID] = item.Outcome
	}
	require.Equal(t, GrokOAuthReconcileOutcomeApplied, outcomes[11])
	require.Equal(t, GrokOAuthReconcileOutcomeSkipped, outcomes[12])
	require.Equal(t, GrokOAuthReconcileOutcomeApplied, outcomes[13])

	_, setErrorIDs, updatedIDs, _ := repo.snapshot()
	sort.Slice(updatedIDs, func(i, j int) bool { return updatedIDs[i] < updatedIDs[j] })
	require.Equal(t, []int64{11, 13}, updatedIDs)
	require.Empty(t, setErrorIDs, "a concurrently reauthorized row must keep its fresh active state")
	require.Equal(t, 2, invalidator.count())
	require.Equal(t, []int64{11, 12, 13}, refresher.snapshotCalls())

	latest, err := repo.GetByID(context.Background(), 12)
	require.NoError(t, err)
	require.Equal(t, StatusActive, latest.Status)
	require.True(t, latest.Schedulable)
	require.Equal(t, "fresh-refresh", latest.GetGrokRefreshToken())
	require.Equal(t, "fresh-access", latest.GetGrokAccessToken())
}
