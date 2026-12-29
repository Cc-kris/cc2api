package service

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type internal500ScopeCounterCacheStub struct {
	incrementCount int64
	incrementCalls []int64
}

func (m *internal500ScopeCounterCacheStub) IncrementInternal500Count(_ context.Context, accountID int64) (int64, error) {
	m.incrementCalls = append(m.incrementCalls, accountID)
	return m.incrementCount, nil
}

func (m *internal500ScopeCounterCacheStub) ResetInternal500Count(_ context.Context, _ int64) error {
	return nil
}

type internal500ScopeTempUnschedCall struct {
	accountID int64
	until     time.Time
	reason    string
}

type internal500ScopeSetErrorCall struct {
	accountID int64
	reason    string
}

type internal500ScopeModelLimitCall struct {
	accountID int64
	scope     string
	resetAt   time.Time
}

type internal500ScopeRepoStub struct {
	AccountRepository
	tempUnschedCalls []internal500ScopeTempUnschedCall
	setErrorCalls    []internal500ScopeSetErrorCall
	modelLimitCalls  []internal500ScopeModelLimitCall
}

func (r *internal500ScopeRepoStub) SetTempUnschedulable(_ context.Context, id int64, until time.Time, reason string) error {
	r.tempUnschedCalls = append(r.tempUnschedCalls, internal500ScopeTempUnschedCall{accountID: id, until: until, reason: reason})
	return nil
}

func (r *internal500ScopeRepoStub) SetError(_ context.Context, id int64, errorMsg string) error {
	r.setErrorCalls = append(r.setErrorCalls, internal500ScopeSetErrorCall{accountID: id, reason: errorMsg})
	return nil
}

func (r *internal500ScopeRepoStub) SetModelRateLimit(_ context.Context, id int64, scope string, resetAt time.Time) error {
	r.modelLimitCalls = append(r.modelLimitCalls, internal500ScopeModelLimitCall{accountID: id, scope: scope, resetAt: resetAt})
	return nil
}

// An INTERNAL 500 on an image model is the image endpoint failing, not the account: it must not
// take the account's text models (Argon, Flash) down with it.
func TestInternal500OnImageModelCoolsOnlyThatModel(t *testing.T) {
	repo := &internal500ScopeRepoStub{}
	cache := &internal500ScopeCounterCacheStub{incrementCount: 1}
	schedulerCache := &cowRaceSchedulerCache{}
	svc := &AntigravityGatewayService{
		accountRepo:       repo,
		internal500Cache:  cache,
		schedulerSnapshot: NewSchedulerSnapshotService(schedulerCache, nil, nil, nil, nil),
	}
	originalExtra := map[string]any{"existing": "keep"}
	account := &Account{ID: 2, Name: "ag", Platform: PlatformAntigravity, Extra: originalExtra}

	before := time.Now()
	svc.handleInternal500ForModel(context.Background(), "[test]", account, "gemini-3.1-flash-image")

	require.Empty(t, cache.incrementCalls, "an image 500 must not count toward the account penalty")
	require.Empty(t, repo.tempUnschedCalls, "an image 500 must not make the account unschedulable")
	require.Empty(t, repo.setErrorCalls)
	require.Len(t, repo.modelLimitCalls, 1)
	call := repo.modelLimitCalls[0]
	require.Equal(t, "gemini-3.1-flash-image", call.scope, "only the image model is cooled, not antigravity:gemini")
	require.WithinDuration(t, before.Add(defaultInternal500ImageCooldown), call.resetAt, 2*time.Second)
	require.Len(t, originalExtra, 1, "COW snapshot update must not mutate original Extra map in place")
	require.True(t, account.isModelRateLimitedWithContext(context.Background(), "gemini-3.1-flash-image"))
	require.False(t, account.isModelRateLimitedWithContext(context.Background(), "gemini-4-argon-high"))
	require.False(t, account.isModelRateLimitedWithContext(context.Background(), "gemini-3.8-flash"))
}

func TestInternal500OnTextModelKeepsTheAccountPenalty(t *testing.T) {
	repo := &internal500ScopeRepoStub{}
	cache := &internal500ScopeCounterCacheStub{incrementCount: 1}
	svc := &AntigravityGatewayService{accountRepo: repo, internal500Cache: cache}
	account := &Account{ID: 2, Name: "ag", Platform: PlatformAntigravity}

	svc.handleInternal500ForModel(context.Background(), "[test]", account, "gemini-4-argon-high")

	require.Len(t, cache.incrementCalls, 1)
	require.Len(t, repo.tempUnschedCalls, 1)
	require.Empty(t, repo.modelLimitCalls)
}

func TestInternal500ImageCooldownFromEnv(t *testing.T) {
	t.Setenv(internal500ImageCooldownEnv, "45")
	require.Equal(t, 45*time.Second, internal500ImageCooldown())
	for _, invalid := range []string{"0", "-10", "bad"} {
		t.Setenv(internal500ImageCooldownEnv, invalid)
		require.Equal(t, defaultInternal500ImageCooldown, internal500ImageCooldown(), "invalid value %q must fall back", invalid)
	}
}

// The account penalty tiers default to upstream's values and can be shortened per deployment.
func TestInternal500PenaltyTiersFromEnv(t *testing.T) {
	tier1, tier2, disable := internal500PenaltyTiers()
	require.Equal(t, internal500PenaltyTier1Duration, tier1)
	require.Equal(t, internal500PenaltyTier2Duration, tier2)
	require.True(t, disable, "upstream disables the account on the third round")

	t.Setenv(internal500Tier1Env, "120")
	t.Setenv(internal500Tier2Env, "600")
	t.Setenv(internal500DisableEnv, "false")
	tier1, tier2, disable = internal500PenaltyTiers()
	require.Equal(t, 2*time.Minute, tier1)
	require.Equal(t, 10*time.Minute, tier2)
	require.False(t, disable)

	t.Setenv(internal500Tier1Env, "0")
	t.Setenv(internal500Tier2Env, "-5")
	t.Setenv(internal500DisableEnv, "not-a-bool")
	tier1, tier2, disable = internal500PenaltyTiers()
	require.Equal(t, internal500PenaltyTier1Duration, tier1)
	require.Equal(t, internal500PenaltyTier2Duration, tier2)
	require.True(t, disable)
}

func TestInternal500PenaltyUsesConfiguredTiers(t *testing.T) {
	t.Setenv(internal500Tier1Env, "120")
	t.Setenv(internal500Tier2Env, "600")
	t.Setenv(internal500DisableEnv, "false")

	for _, tc := range []struct {
		count int64
		want  time.Duration
	}{{1, 2 * time.Minute}, {2, 10 * time.Minute}, {3, 10 * time.Minute}, {7, 10 * time.Minute}} {
		repo := &internal500ScopeRepoStub{}
		svc := &AntigravityGatewayService{accountRepo: repo}
		before := time.Now()
		svc.applyInternal500Penalty(context.Background(), "[test]", &Account{ID: 9, Name: "ag"}, tc.count)
		require.Empty(t, repo.setErrorCalls, "count=%d must not disable the account when disabled by env", tc.count)
		require.Len(t, repo.tempUnschedCalls, 1, "count=%d", tc.count)
		require.WithinDuration(t, before.Add(tc.want), repo.tempUnschedCalls[0].until, 2*time.Second, "count=%d", tc.count)
	}
}
