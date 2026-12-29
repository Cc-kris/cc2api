//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/stretchr/testify/require"
)

const openCodeGoUsageFixture = `{"usage":{"rolling":{"status":"ok","percent":6,"resetsAt":"2026-08-13T18:26:39.281Z"},"weekly":{"status":"ok","percent":2,"resetsAt":"2026-08-17T00:00:00.281Z"},"monthly":{"status":"ok","percent":1,"resetsAt":"2026-09-13T13:24:47.281Z"}}}`

type openCodeGoUsageTestSettingRepo struct {
	SettingRepository
	mu     sync.Mutex
	values map[string]string
}

func (r *openCodeGoUsageTestSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.values == nil {
		return "", ErrSettingNotFound
	}
	v, ok := r.values[key]
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *openCodeGoUsageTestSettingRepo) Set(_ context.Context, key, value string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.values == nil {
		r.values = make(map[string]string)
	}
	r.values[key] = value
	return nil
}

type openCodeGoUsageTestRepo struct {
	AccountRepository
	mu                 sync.Mutex
	accounts           map[int64]*Account
	due                []Account
	groupResolveCalls  atomic.Int64
	getByIDCalls       atomic.Int64
	disableAutoCalls   atomic.Int64
	disableAutoAttempt atomic.Int64
}

func cloneTestMap(src map[string]any) map[string]any {
	if src == nil {
		return map[string]any{}
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func (r *openCodeGoUsageTestRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.getByIDCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	account := r.accounts[id]
	if account == nil {
		return nil, ErrAccountNotFound
	}
	clone := *account
	clone.Credentials = cloneTestMap(account.Credentials)
	clone.Extra = cloneTestMap(account.Extra)
	return &clone, nil
}

func (r *openCodeGoUsageTestRepo) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	result := make([]*Account, 0, len(ids))
	for _, id := range ids {
		if account := r.accounts[id]; account != nil {
			result = append(result, account)
		}
	}
	return result, nil
}

func (r *openCodeGoUsageTestRepo) ListOpenCodeGoUsageGroupAccounts(_ context.Context, anchors []*Account) ([]Account, error) {
	r.groupResolveCalls.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	wanted := make(map[string]struct{}, len(anchors))
	for _, anchor := range anchors {
		if fingerprint, ok := openCodeGoUsageGroupFingerprint(anchor); ok {
			wanted[fingerprint] = struct{}{}
		}
	}
	result := make([]Account, 0, len(r.accounts))
	for _, account := range r.accounts {
		fingerprint, ok := openCodeGoUsageGroupFingerprint(account)
		if _, match := wanted[fingerprint]; !ok || !match {
			continue
		}
		result = append(result, cloneOpenCodeGoUsageTestAccount(*account))
	}
	return result, nil
}

func (r *openCodeGoUsageTestRepo) SetOpenCodeGoUsageAutoRefresh(_ context.Context, expected *Account, enabled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	members, err := r.openCodeGoGroupMembersLocked(expected)
	if err != nil {
		return err
	}
	for _, account := range members {
		applyOpenCodeGoUsageTestManagedExtra(account, expected)
		account.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = enabled
	}
	return nil
}

func (r *openCodeGoUsageTestRepo) UpdateOpenCodeGoUsageSnapshot(_ context.Context, expected *Account, snapshot *OpenCodeGoUsageSnapshot) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	members, err := r.openCodeGoGroupMembersLocked(expected)
	if err != nil {
		return err
	}
	for _, account := range members {
		applyOpenCodeGoUsageTestManagedExtra(account, expected)
		account.Extra[OpenCodeGoUsageSnapshotExtraKey] = snapshot
	}
	return nil
}

func (r *openCodeGoUsageTestRepo) DisableOpenCodeGoUsageAutoRefresh(_ context.Context, expected *Account) error {
	r.disableAutoAttempt.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	members, err := r.openCodeGoGroupMembersLocked(expected)
	if err != nil {
		return err
	}
	for _, account := range members {
		applyOpenCodeGoUsageTestManagedExtra(account, expected)
		account.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = false
		delete(account.Extra, OpenCodeGoUsageSnapshotExtraKey)
	}
	r.disableAutoCalls.Add(1)
	return nil
}

func (r *openCodeGoUsageTestRepo) openCodeGoGroupMembersLocked(expected *Account) ([]*Account, error) {
	anchor := r.accounts[expected.ID]
	if !sameOpenCodeGoUsageTestIdentity(anchor, expected) {
		return nil, ErrOpenCodeGoUsageIdentityChanged
	}
	fingerprint, ok := openCodeGoUsageGroupFingerprint(expected)
	if !ok {
		return nil, ErrOpenCodeGoUsageAccountInvalid
	}
	members := make([]*Account, 0, len(r.accounts))
	for _, account := range r.accounts {
		candidate, valid := openCodeGoUsageGroupFingerprint(account)
		if valid && candidate == fingerprint {
			if account.Extra == nil {
				account.Extra = make(map[string]any)
			}
			members = append(members, account)
		}
	}
	return members, nil
}

func applyOpenCodeGoUsageTestManagedExtra(account, source *Account) {
	for _, key := range []string{OpenCodeGoUsageAutoRefreshExtraKey, OpenCodeGoUsageSnapshotExtraKey} {
		delete(account.Extra, key)
		if value, ok := source.Extra[key]; ok {
			account.Extra[key] = value
		}
	}
}

func sameOpenCodeGoUsageTestIdentity(left, right *Account) bool {
	return left != nil && right != nil && left.Platform == right.Platform && left.Type == right.Type &&
		reflect.DeepEqual(left.Credentials, right.Credentials) && reflect.DeepEqual(left.ProxyID, right.ProxyID)
}

func (r *openCodeGoUsageTestRepo) ListDueOpenCodeGoUsageAccounts(_ context.Context, _ time.Time, _, _ time.Duration, limit int) ([]Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.due) > 0 {
		out := make([]Account, 0, min(limit, len(r.due)))
		for _, account := range r.due[:min(limit, len(r.due))] {
			out = append(out, cloneOpenCodeGoUsageTestAccount(account))
		}
		return out, nil
	}
	out := make([]Account, 0, len(r.accounts))
	for _, account := range r.accounts {
		out = append(out, cloneOpenCodeGoUsageTestAccount(*account))
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func cloneOpenCodeGoUsageTestAccount(account Account) Account {
	account.Credentials = cloneTestMap(account.Credentials)
	account.Extra = cloneTestMap(account.Extra)
	return account
}

type openCodeGoUsageHTTPStub struct {
	status         int
	body           []byte
	header         http.Header
	calls          atomic.Int64
	beforeResponse func(*http.Request)
	lastRequest    *http.Request
	lastProxy      string
	mu             sync.Mutex
}

func (s *openCodeGoUsageHTTPStub) Do(req *http.Request, proxyURL string, _ int64, _ int) (*http.Response, error) {
	s.calls.Add(1)
	s.mu.Lock()
	s.lastRequest = req
	s.lastProxy = proxyURL
	s.mu.Unlock()
	if s.beforeResponse != nil {
		s.beforeResponse(req)
	}
	status := s.status
	if status == 0 {
		status = http.StatusOK
	}
	header := s.header
	if header == nil {
		header = http.Header{"Content-Type": []string{"application/json"}}
	}
	return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(s.body)), Request: req}, nil
}

func (s *openCodeGoUsageHTTPStub) DoWithTLS(req *http.Request, proxyURL string, accountID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return s.Do(req, proxyURL, accountID, concurrency)
}

func openCodeGoUsageAccount(id int64) *Account {
	return &Account{
		ID: id, Name: fmt.Sprintf("opencode-%d", id), Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"base_url": "https://opencode.ai/zen/go/v1", "api_key": fmt.Sprintf("key-%d", id)},
		Extra:       map[string]any{}, Status: StatusActive, Schedulable: true, Concurrency: 1,
	}
}

func newOpenCodeGoUsageTestService(t *testing.T, repo *openCodeGoUsageTestRepo, upstream HTTPUpstream, settingsRepo SettingRepository) *OpenCodeGoUsageService {
	t.Helper()
	svc := NewOpenCodeGoUsageService(repo, upstream, NewSettingService(settingsRepo, nil))
	t.Cleanup(svc.Stop)
	return svc
}

func TestOpenCodeGoUsageParseJSON200AndLenient(t *testing.T) {
	data, err := parseOpenCodeGoUsageJSON([]byte(openCodeGoUsageFixture))
	require.NoError(t, err)
	require.Equal(t, "ok", data.Rolling.Status)
	require.Equal(t, 6.0, data.Rolling.Percent)
	require.Equal(t, 2.0, data.Weekly.Percent)
	require.Equal(t, 1.0, data.Monthly.Percent)

	direct, err := parseOpenCodeGoUsageJSON([]byte(`{"rolling":{"status":"ok","percent":6,"resetsAt":"2026-08-13T18:26:39.281Z"}}`))
	require.NoError(t, err)
	require.Equal(t, 6.0, direct.Rolling.Percent)
	require.Zero(t, direct.Weekly.Percent)

	_, err = parseOpenCodeGoUsageJSON([]byte(`{"usage": {broken`))
	require.Error(t, err)
}

func TestOpenCodeGoUsageRefresh200_401_403_AndFailurePreservesPreviousData(t *testing.T) {
	now := time.Now().UTC()
	account := openCodeGoUsageAccount(7)
	account.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = true
	repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{7: account}}
	stub := &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture)}
	svc := newOpenCodeGoUsageTestService(t, repo, stub, &openCodeGoUsageTestSettingRepo{})
	svc.now = func() time.Time { return now }

	state, err := svc.Refresh(context.Background(), 7)
	require.NoError(t, err)
	require.True(t, state.Eligible)
	require.True(t, state.AutoRefreshEnabled)
	require.Equal(t, OpenCodeGoUsageStatusOK, state.Snapshot.Status)
	require.Equal(t, 6.0, state.Snapshot.Data.Rolling.Percent)
	require.Equal(t, "Bearer key-7", stub.lastRequest.Header.Get("Authorization"))
	require.Equal(t, "https://opencode.ai/zen/go/v1/usage", stub.lastRequest.URL.String())

	// 403 records neutral "forbidden" and preserves previous window data.
	now = now.Add(time.Minute)
	stub.status = http.StatusForbidden
	stub.body = nil
	state, err = svc.Refresh(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, OpenCodeGoUsageStatusFailed, state.Snapshot.Status)
	require.Equal(t, http.StatusForbidden, state.Snapshot.HTTPStatus)
	require.Equal(t, "forbidden", state.Snapshot.LastError)
	require.NotNil(t, state.Snapshot.Data, "403 must keep previous usage windows")
	require.Equal(t, 6.0, state.Snapshot.Data.Rolling.Percent)

	// 401 records unauthorized and preserves auto_refresh and previous data.
	now = now.Add(time.Minute)
	stub.status = http.StatusUnauthorized
	state, err = svc.Refresh(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, OpenCodeGoUsageStatusUnauthorized, state.Snapshot.Status)
	require.Equal(t, "unauthorized", state.Snapshot.LastError)
	require.Equal(t, 2, state.Snapshot.FailureCount)
	require.True(t, openCodeGoUsageAutoRefreshEnabled(account))
	require.NotNil(t, state.Snapshot.Data)
}

func TestNextOpenCodeGoUsageDelayRetryAfterBounds(t *testing.T) {
	// Negative Retry-After is clamped to 0 (normal local backoff applies).
	delay := nextOpenCodeGoUsageDelay(15, 1, -10*time.Minute)
	require.GreaterOrEqual(t, delay, 13*time.Minute)
	require.LessOrEqual(t, delay, 17*time.Minute)

	// Valid Retry-After higher than local backoff is honored.
	delay = nextOpenCodeGoUsageDelay(15, 1, 2*time.Hour)
	require.GreaterOrEqual(t, delay, 2*time.Hour)
	require.LessOrEqual(t, delay, 2*time.Hour+5*time.Minute)

	// Excessive Retry-After is strictly capped at 24h (never > 24h).
	for range 50 {
		delay = nextOpenCodeGoUsageDelay(15, 1, 48*time.Hour)
		require.Equal(t, opencodeGoUsageMaxDelay, delay)
	}

	// HTTP-date and negative/bogus/overflow header parsing.
	now := time.Date(2026, time.August, 15, 10, 0, 0, 0, time.UTC)
	require.Zero(t, retryAfter(http.Header{"Retry-After": []string{"-30"}}, now))
	require.Zero(t, retryAfter(http.Header{"Retry-After": []string{"0"}}, now))
	require.Zero(t, retryAfter(http.Header{"Retry-After": []string{"-999999999999999999999"}}, now))
	require.Zero(t, retryAfter(http.Header{"Retry-After": []string{"not-a-date"}}, now))
	require.Zero(t, retryAfter(http.Header{"Retry-After": []string{now.Add(-time.Hour).Format(http.TimeFormat)}}, now))
	require.Equal(t, 30*time.Minute, retryAfter(http.Header{"Retry-After": []string{now.Add(30 * time.Minute).Format(http.TimeFormat)}}, now))
	require.Equal(t, opencodeGoUsageMaxDelay, retryAfter(http.Header{"Retry-After": []string{now.Add(48 * time.Hour).Format(http.TimeFormat)}}, now))

	// Huge integers (including int64*time.Second overflow boundaries & strconv.ErrRange) clamp to 24h without wrapping negative.
	for _, raw := range []string{"86400", "9223372036", "9223372037", "999999999999999999999", "+999999999999999999999"} {
		require.Equal(t, opencodeGoUsageMaxDelay, retryAfter(http.Header{"Retry-After": []string{raw}}, now), "Retry-After=%s", raw)
	}
}

func TestOpenCodeGoUsageRefreshClampsHugeRetryAfter(t *testing.T) {
	for _, raw := range []string{"99999999", "9223372036", "9223372037", "999999999999999999999"} {
		t.Run("Retry-After="+raw, func(t *testing.T) {
			now := time.Now().UTC()
			account := openCodeGoUsageAccount(7)
			repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{7: account}}
			stub := &openCodeGoUsageHTTPStub{
				status: http.StatusTooManyRequests,
				header: http.Header{"Retry-After": []string{raw}},
			}
			svc := newOpenCodeGoUsageTestService(t, repo, stub, &openCodeGoUsageTestSettingRepo{})
			svc.now = func() time.Time { return now }

			state, err := svc.Refresh(context.Background(), 7)
			require.NoError(t, err)
			require.Equal(t, OpenCodeGoUsageStatusFailed, state.Snapshot.Status)
			require.Equal(t, now.Add(24*time.Hour), state.Snapshot.NextRefreshAt)
		})
	}
}

func TestOpenCodeGoUsageManualRefreshThrottle(t *testing.T) {
	now := time.Now().UTC()
	account := openCodeGoUsageAccount(7)
	account.Extra[OpenCodeGoUsageSnapshotExtraKey] = &OpenCodeGoUsageSnapshot{
		Status: OpenCodeGoUsageStatusOK, LastAttemptAt: now.Add(-2 * time.Second),
	}
	repo := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{7: account}}
	stub := &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture)}
	svc := newOpenCodeGoUsageTestService(t, repo, stub, &openCodeGoUsageTestSettingRepo{})
	svc.now = func() time.Time { return now }

	_, err := svc.Refresh(context.Background(), 7)
	require.True(t, errors.Is(err, ErrOpenCodeGoUsageRefreshRateLimited))
	require.Zero(t, stub.calls.Load())
	var appErr *infraerrors.ApplicationError
	require.ErrorAs(t, err, &appErr)
	require.NotEmpty(t, appErr.Metadata["retry_after_seconds"])

	// After 30s window, manual refresh succeeds.
	svc.now = func() time.Time { return now.Add(30 * time.Second) }
	state, err := svc.Refresh(context.Background(), 7)
	require.NoError(t, err)
	require.Equal(t, OpenCodeGoUsageStatusOK, state.Snapshot.Status)
	require.Equal(t, int64(1), stub.calls.Load())
}

func TestOpenCodeGoUsageAutoRefreshDueRulesAndMinFetchFloor(t *testing.T) {
	debounce := time.Minute
	maxWait := time.Hour
	now := time.Date(2026, time.July, 25, 12, 0, 0, 0, time.UTC)
	fetched := now.Add(-30 * time.Minute)
	ptr := func(ts time.Time) *time.Time { return &ts }

	require.True(t, openCodeGoUsageIsAutoRefreshDue(nil, nil, now, debounce, maxWait))
	okSnap := &OpenCodeGoUsageSnapshot{Status: OpenCodeGoUsageStatusOK, FetchedAt: ptr(fetched), LastAttemptAt: fetched}
	require.False(t, openCodeGoUsageIsAutoRefreshDue(okSnap, nil, now, debounce, maxWait))
	require.False(t, openCodeGoUsageIsAutoRefreshDue(okSnap, ptr(now.Add(-30*time.Second)), now, debounce, maxWait))
	require.True(t, openCodeGoUsageIsAutoRefreshDue(okSnap, ptr(now.Add(-time.Minute)), now, debounce, maxWait))

	// Continuous activity forces refresh at fetchedAt + maxWait.
	oldFetched := now.Add(-2 * time.Hour)
	oldSnap := &OpenCodeGoUsageSnapshot{Status: OpenCodeGoUsageStatusOK, FetchedAt: ptr(oldFetched), LastAttemptAt: oldFetched}
	require.True(t, openCodeGoUsageIsAutoRefreshDue(oldSnap, ptr(now), now, debounce, maxWait))

	// 5m hard floor between successful fetches.
	recent := now.Add(-2 * time.Minute)
	recentSnap := &OpenCodeGoUsageSnapshot{Status: OpenCodeGoUsageStatusOK, FetchedAt: ptr(recent), LastAttemptAt: recent}
	dueAt, ok := openCodeGoUsageAutoRefreshDueAt(recentSnap, ptr(now.Add(-time.Minute)), debounce, maxWait)
	require.True(t, ok)
	require.Equal(t, recent.Add(OpenCodeGoUsageMinFetchInterval), dueAt)
	require.False(t, openCodeGoUsageIsAutoRefreshDue(recentSnap, ptr(now.Add(-time.Minute)), now, debounce, maxWait))

	// Failure backoff wins over debounce.
	failSnap := &OpenCodeGoUsageSnapshot{
		Status: OpenCodeGoUsageStatusFailed, FetchedAt: ptr(fetched),
		LastAttemptAt: now.Add(-10 * time.Minute), NextRefreshAt: now.Add(20 * time.Minute),
	}
	require.False(t, openCodeGoUsageIsAutoRefreshDue(failSnap, ptr(now.Add(-time.Minute)), now, debounce, maxWait))
	failSnap.NextRefreshAt = now.Add(-time.Second)
	require.True(t, openCodeGoUsageIsAutoRefreshDue(failSnap, ptr(now.Add(-time.Minute)), now, debounce, maxWait))
}

func TestOpenCodeGoUsageGroupSharingSingleflightAndIdentityChanged(t *testing.T) {
	first := openCodeGoUsageAccount(91)
	first.Credentials["api_key"] = "shared-key"
	first.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = true
	second := &Account{
		ID: 92, Name: "opencode-platform", Platform: PlatformOpenCodeGo, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"account_mode": AccountModeGo, "api_key": "shared-key"},
		Extra:       map[string]any{OpenCodeGoUsageAutoRefreshExtraKey: true},
		Status:      StatusActive, Schedulable: true, Concurrency: 1,
	}
	repo := &openCodeGoUsageTestRepo{
		accounts: map[int64]*Account{first.ID: first, second.ID: second},
		due:      []Account{*first, *second},
	}
	settingsRepo := &openCodeGoUsageTestSettingRepo{values: map[string]string{
		SettingKeyOpenCodeGoUsageSettings: `{"enabled":true,"interval_minutes":15}`,
	}}
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	upstream := &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture), beforeResponse: func(*http.Request) {
		once.Do(func() { close(started) })
		<-release
	}}
	svc := newOpenCodeGoUsageTestService(t, repo, upstream, settingsRepo)

	errs := make(chan error, 2)
	go func() { _, err := svc.Refresh(context.Background(), first.ID); errs <- err }()
	<-started
	loadsBeforeSecond := repo.getByIDCalls.Load()
	go func() { _, err := svc.Refresh(context.Background(), second.ID); errs <- err }()
	require.Eventually(t, func() bool {
		return repo.getByIDCalls.Load() > loadsBeforeSecond
	}, 5*time.Second, time.Millisecond)
	close(release)
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	require.Equal(t, int64(1), upstream.calls.Load())
	require.Equal(t, true, first.Extra[OpenCodeGoUsageAutoRefreshExtraKey])
	require.Equal(t, true, second.Extra[OpenCodeGoUsageAutoRefreshExtraKey])
	require.Equal(t, decodeOpenCodeGoUsageSnapshot(first.Extra), decodeOpenCodeGoUsageSnapshot(second.Extra))

	// RunDue deduplicates the shared cross-platform group.
	delete(first.Extra, OpenCodeGoUsageSnapshotExtraKey)
	delete(second.Extra, OpenCodeGoUsageSnapshotExtraKey)
	upstream.beforeResponse = nil
	require.NoError(t, svc.RunDue(context.Background()))
	require.Equal(t, int64(2), upstream.calls.Load())

	// IdentityChanged disables old group auto-refresh cleanly.
	missingProxyID := int64(99)
	acc := openCodeGoUsageAccount(14)
	acc.Extra[OpenCodeGoUsageAutoRefreshExtraKey] = true
	acc.ProxyID = &missingProxyID
	acc.Proxy = nil
	repo2 := &openCodeGoUsageTestRepo{accounts: map[int64]*Account{14: acc}}
	upstream2 := &openCodeGoUsageHTTPStub{body: []byte(openCodeGoUsageFixture)}
	svc2 := newOpenCodeGoUsageTestService(t, repo2, upstream2, settingsRepo)
	require.NoError(t, svc2.RunDue(context.Background()))
	require.Equal(t, int64(1), repo2.disableAutoCalls.Load())
	require.Equal(t, false, acc.Extra[OpenCodeGoUsageAutoRefreshExtraKey])
	require.Zero(t, upstream2.calls.Load())
}

func TestOpenCodeGoUsageSettingsValidationAndLegacyCompatibility(t *testing.T) {
	repo := &openCodeGoUsageTestSettingRepo{}
	settingsService := NewSettingService(repo, nil)
	settings, err := settingsService.GetOpenCodeGoUsageSettings(context.Background())
	require.NoError(t, err)
	require.False(t, settings.Enabled)
	require.Equal(t, 15, settings.IntervalMinutes)
	require.Equal(t, 1, settings.DebounceMinutes)

	require.Error(t, settingsService.SetOpenCodeGoUsageSettings(context.Background(), &OpenCodeGoUsageSettings{Enabled: true, IntervalMinutes: 1}))
	require.Error(t, settingsService.SetOpenCodeGoUsageSettings(context.Background(), &OpenCodeGoUsageSettings{Enabled: true, IntervalMinutes: 2000}))
	require.Error(t, settingsService.SetOpenCodeGoUsageSettings(context.Background(), &OpenCodeGoUsageSettings{Enabled: true, IntervalMinutes: 30, DebounceMinutes: 61}))
	require.Error(t, settingsService.SetOpenCodeGoUsageSettings(context.Background(), &OpenCodeGoUsageSettings{Enabled: true, IntervalMinutes: 5, DebounceMinutes: 5}))

	// Legacy client omitting debounce_minutes defaults to 1.
	require.NoError(t, settingsService.SetOpenCodeGoUsageSettings(context.Background(), &OpenCodeGoUsageSettings{Enabled: true, IntervalMinutes: 30, DebounceMinutes: 0}))
	settings, err = settingsService.GetOpenCodeGoUsageSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, settings.DebounceMinutes)

	// Legacy stored JSON without debounce_minutes defaults to 1.
	repo.values[SettingKeyOpenCodeGoUsageSettings] = `{"enabled":true,"interval_minutes":45}`
	settings, err = settingsService.GetOpenCodeGoUsageSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, 45, settings.IntervalMinutes)
	require.Equal(t, 1, settings.DebounceMinutes)
}

func TestOpenCodeGoSchedulingThresholdEvaluation(t *testing.T) {
	now := time.Date(2026, time.August, 15, 10, 0, 0, 0, time.UTC)
	rollingReset := now.Add(2 * time.Hour)
	weeklyReset := now.Add(48 * time.Hour)

	goAccount := &Account{
		ID:       501,
		Platform: PlatformOpenCodeGo,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":      "sk-go",
			"account_mode": AccountModeGo,
		},
		Extra: map[string]any{
			OpenCodeGoUsageSnapshotExtraKey: &OpenCodeGoUsageSnapshot{
				Status: OpenCodeGoUsageStatusOK,
				Data: &OpenCodeGoUsageData{
					Rolling: OpenCodeGoUsageWindow{Status: "ok", Percent: 85, ResetsAt: rollingReset},
					Weekly:  OpenCodeGoUsageWindow{Status: "ok", Percent: 92, ResetsAt: weeklyReset},
					Monthly: OpenCodeGoUsageWindow{Status: "ok", Percent: 30, ResetsAt: now.Add(20 * 24 * time.Hour)},
				},
			},
		},
	}

	decision := EvaluateAccountSchedulingThreshold(goAccount, map[string]int{PlatformOpenCodeGo: 80}, now)
	require.True(t, decision.ShouldPause)
	require.Equal(t, "weekly", decision.Window)
	require.Equal(t, 92.0, decision.UsedPercent)
	require.NotNil(t, decision.Until)
	require.True(t, weeklyReset.Equal(*decision.Until))

	// After both windows reset, account resumes scheduling.
	resumed := EvaluateAccountSchedulingThreshold(goAccount, map[string]int{PlatformOpenCodeGo: 80}, weeklyReset.Add(time.Minute))
	require.False(t, resumed.ShouldPause)

	// Zen payg accounts never pause on subscription thresholds.
	zenAccount := *goAccount
	zenAccount.Credentials = map[string]any{"api_key": "sk-zen", "account_mode": AccountModeZen}
	require.False(t, EvaluateAccountSchedulingThreshold(&zenAccount, map[string]int{PlatformOpenCodeGo: 50}, now).ShouldPause)
}

func TestScheduleOpenCodeGoUsageActivityOnlyForOpenCode(t *testing.T) {
	deferred := &DeferredService{}
	openCode := openCodeGoUsageAccount(1)
	other := openCodeGoUsageAccount(2)
	other.Credentials["base_url"] = "https://opencode.ai/v1"

	scheduleOpenCodeGoUsageActivity(deferred, openCode)
	scheduleOpenCodeGoUsageActivity(deferred, other)
	scheduleOpenCodeGoUsageActivity(nil, openCode)
	scheduleOpenCodeGoUsageActivity(deferred, nil)
}
