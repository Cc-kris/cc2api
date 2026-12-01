package service

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type openAIAPIKeyHealthSettingRepo struct {
	SettingRepository
	value    string
	getCalls int
}

func (r *openAIAPIKeyHealthSettingRepo) GetValue(context.Context, string) (string, error) {
	r.getCalls++
	return r.value, nil
}

type openAIAPIKeyHealthAccountRepo struct {
	AccountRepository
	setCalls int
	reason   string
	until    time.Time
	// stored is the fresh row returned by GetByID. Nil means no existing cooldown.
	stored *Account
}

func (r *openAIAPIKeyHealthAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	if r.stored != nil {
		return r.stored, nil
	}
	return &Account{ID: id}, nil
}

func (r *openAIAPIKeyHealthAccountRepo) SetTempUnschedulable(_ context.Context, _ int64, until time.Time, reason string) error {
	r.setCalls++
	r.reason = reason
	r.until = until
	return nil
}

type openAIAPIKeyHealthCacheStub struct {
	TempUnschedCache
	recordCalls int
	setCalls    int
	tripped     bool
}

func (c *openAIAPIKeyHealthCacheStub) RecordOpenAIAPIKeyHealthFailure(context.Context, int64, int, int) (int64, bool, error) {
	c.recordCalls++
	return 3, c.tripped, nil
}

func (c *openAIAPIKeyHealthCacheStub) SetTempUnsched(context.Context, int64, *TempUnschedState) error {
	c.setCalls++
	return nil
}

type openAIAPIKeyHealthRuntimeBlocker struct{ calls int }

func (b *openAIAPIKeyHealthRuntimeBlocker) BlockAccountScheduling(*Account, time.Time, string) {
	b.calls++
}
func (*openAIAPIKeyHealthRuntimeBlocker) ClearAccountSchedulingBlock(int64) {}

func openAIHealthPoolAccount() *Account {
	return &Account{
		ID:       42,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"pool_mode": true,
		},
	}
}

func TestClassifyOpenAIAPIKeyHealthFailureExclusions(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		eligible bool
	}{
		{name: "account attributed 502", err: &UpstreamFailoverError{StatusCode: http.StatusBadGateway}, eligible: true},
		{name: "request scoped capacity", err: &UpstreamFailoverError{StatusCode: 529, Scope: GatewayFailureScopeRequest}},
		{name: "provider scoped overload", err: &UpstreamFailoverError{StatusCode: 529, Scope: GatewayFailureScopeProvider}},
		{name: "dedicated same account retry", err: &UpstreamFailoverError{StatusCode: http.StatusTooManyRequests, RetryableOnSameAccount: true}},
		{name: "credential disable path", err: &UpstreamFailoverError{StatusCode: http.StatusUnauthorized, Stage: GatewayFailureStageAccountAuth, Scope: GatewayFailureScopeAccount}},
		{name: "client request", err: &UpstreamFailoverError{StatusCode: http.StatusBadRequest}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, eligible := classifyOpenAIAPIKeyHealthFailure(tt.err)
			require.Equal(t, tt.eligible, eligible)
		})
	}
}

func TestOpenAIAPIKeyHealthBreakerDefaultDisabled(t *testing.T) {
	settings := NewSettingService(&openAIAPIKeyHealthSettingRepo{}, &config.Config{})
	cache := &openAIAPIKeyHealthCacheStub{tripped: true}
	svc := NewRateLimitService(&openAIAPIKeyHealthAccountRepo{}, nil, &config.Config{}, nil, cache)
	svc.SetSettingService(settings)
	svc.SetOpenAIAPIKeyHealthCache(cache)

	require.False(t, svc.ObserveOpenAIAPIKeyHealthFailure(context.Background(), openAIHealthPoolAccount(), &UpstreamFailoverError{StatusCode: http.StatusBadGateway}))
	require.Zero(t, cache.recordCalls)
}

func TestOpenAIAPIKeyHealthBreakerTripsPersistedAndRuntimeState(t *testing.T) {
	encoded, err := json.Marshal(OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 1, FailureThreshold: 3, CooldownMinutes: 5})
	require.NoError(t, err)
	settings := NewSettingService(&openAIAPIKeyHealthSettingRepo{value: string(encoded)}, &config.Config{})
	cache := &openAIAPIKeyHealthCacheStub{tripped: true}
	repo := &openAIAPIKeyHealthAccountRepo{}
	blocker := &openAIAPIKeyHealthRuntimeBlocker{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)
	svc.SetSettingService(settings)
	svc.SetOpenAIAPIKeyHealthCache(cache)
	svc.SetAccountRuntimeBlocker(blocker)
	account := openAIHealthPoolAccount()

	require.True(t, svc.ObserveOpenAIAPIKeyHealthFailure(context.Background(), account, &UpstreamFailoverError{StatusCode: http.StatusBadGateway, ResponseBody: []byte(`{"error":"upstream"}`)}))
	require.Equal(t, 1, cache.recordCalls)
	require.Equal(t, 1, cache.setCalls)
	require.Equal(t, 1, repo.setCalls)
	require.Equal(t, 1, blocker.calls)
	require.Nil(t, account.TempUnschedulableUntil, "shared Account pointer must not be mutated")
	require.Contains(t, repo.reason, openAIAPIKeyHealthBreakerReason)
	require.NotContains(t, repo.reason, `"error":"upstream"`, "upstream body must not be persisted")
}

// TestOpenAIAPIKeyHealthFreshReadBypassesCache asserts the admin merge read sees a stored
// change immediately, while the cached runtime read keeps its 30s snapshot.
func TestOpenAIAPIKeyHealthFreshReadBypassesCache(t *testing.T) {
	first, err := json.Marshal(OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 1, FailureThreshold: 3, CooldownMinutes: 5})
	require.NoError(t, err)
	second, err := json.Marshal(OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 2, FailureThreshold: 4, CooldownMinutes: 6})
	require.NoError(t, err)
	settingRepo := &openAIAPIKeyHealthSettingRepo{value: string(first)}
	settings := NewSettingService(settingRepo, &config.Config{})

	cached, err := settings.GetOpenAIAPIKeyHealthBreakerSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, cached.WindowMinutes)

	settingRepo.value = string(second)

	fresh, err := settings.GetOpenAIAPIKeyHealthBreakerSettingsFresh(context.Background())
	require.NoError(t, err)
	require.Equal(t, 2, fresh.WindowMinutes, "admin merge must read the stored value, not the cache")
	require.Equal(t, 4, fresh.FailureThreshold)

	stillCached, err := settings.GetOpenAIAPIKeyHealthBreakerSettings(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, stillCached.WindowMinutes, "runtime read may keep its cached snapshot")
}

func TestOpenAIAPIKeyHealthSuccessDoesNotTouchSettingsOrCache(t *testing.T) {
	encoded, err := json.Marshal(OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 1, FailureThreshold: 3, CooldownMinutes: 5})
	require.NoError(t, err)
	settingRepo := &openAIAPIKeyHealthSettingRepo{value: string(encoded)}
	settings := NewSettingService(settingRepo, &config.Config{})
	cache := &openAIAPIKeyHealthCacheStub{}
	svc := NewRateLimitService(&openAIAPIKeyHealthAccountRepo{}, nil, &config.Config{}, nil, cache)
	svc.SetSettingService(settings)
	svc.SetOpenAIAPIKeyHealthCache(cache)

	svc.ObserveOpenAIAPIKeyHealthSuccess(context.Background(), openAIHealthPoolAccount())
	svc.ObserveOpenAIAPIKeyHealthSuccess(context.Background(), &Account{ID: 43, Platform: PlatformOpenAI, Type: AccountTypeAPIKey})
	require.Zero(t, settingRepo.getCalls)
	require.Zero(t, cache.recordCalls)
}

// racingBreakerAccountRepo models a concurrent longer temp-unschedulable write that lands
// after the breaker's pre-write GetByID read and before its SetTempUnschedulable call.
// The guard mirrors accountRepository.SetTempUnschedulable: a write applies only when the
// stored expiry is nil or earlier than the new one.
type racingBreakerAccountRepo struct {
	AccountRepository
	row        *time.Time
	concurrent time.Time
	raced      bool
	getCalls   int
	setCalls   int
}

func (r *racingBreakerAccountRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.getCalls++
	acc := &Account{ID: id}
	if r.getCalls > 1 && r.row != nil {
		u := *r.row
		acc.TempUnschedulableUntil = &u
	}
	return acc, nil
}

func (r *racingBreakerAccountRepo) SetTempUnschedulable(_ context.Context, _ int64, until time.Time, _ string) error {
	r.setCalls++
	if !r.raced {
		r.raced = true
		c := r.concurrent
		r.row = &c
	}
	if r.row == nil || r.row.Before(until) {
		u := until
		r.row = &u
	}
	return nil
}

type racingBreakerCache struct {
	TempUnschedCache
	tripped    bool
	stateUntil int64
	setCalls   int
}

func (c *racingBreakerCache) RecordOpenAIAPIKeyHealthFailure(context.Context, int64, int, int) (int64, bool, error) {
	return 3, c.tripped, nil
}

func (c *racingBreakerCache) SetTempUnsched(_ context.Context, _ int64, state *TempUnschedState) error {
	c.setCalls++
	c.stateUntil = state.UntilUnix
	return nil
}

type racingBreakerBlocker struct{ until time.Time }

func (b *racingBreakerBlocker) BlockAccountScheduling(_ *Account, until time.Time, _ string) {
	b.until = until
}
func (*racingBreakerBlocker) ClearAccountSchedulingBlock(int64) {}

// TestOpenAIAPIKeyHealthBreakerKeepsConcurrentLongerCooldown asserts the published cache
// and runtime expiry never shrink below a longer persisted cooldown written concurrently.
func TestOpenAIAPIKeyHealthBreakerKeepsConcurrentLongerCooldown(t *testing.T) {
	encoded, err := json.Marshal(OpenAIAPIKeyHealthBreakerSettings{Enabled: true, WindowMinutes: 1, FailureThreshold: 3, CooldownMinutes: 5})
	require.NoError(t, err)
	settings := NewSettingService(&openAIAPIKeyHealthSettingRepo{value: string(encoded)}, &config.Config{})
	longer := time.Now().Add(60 * time.Minute).Truncate(time.Second)
	repo := &racingBreakerAccountRepo{concurrent: longer}
	cache := &racingBreakerCache{tripped: true}
	blocker := &racingBreakerBlocker{}
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, cache)
	svc.SetSettingService(settings)
	svc.SetOpenAIAPIKeyHealthCache(cache)
	svc.SetAccountRuntimeBlocker(blocker)

	require.True(t, svc.ObserveOpenAIAPIKeyHealthFailure(context.Background(), openAIHealthPoolAccount(), &UpstreamFailoverError{StatusCode: http.StatusBadGateway}))
	require.NotNil(t, repo.row)
	require.False(t, repo.row.Before(longer), "persisted expiry must keep the longer concurrent write")
	require.GreaterOrEqual(t, cache.stateUntil, longer.Unix(), "published cache expiry must not shrink below persisted expiry")
	require.False(t, blocker.until.Before(longer), "runtime blocker expiry must not shrink below persisted expiry")
}
