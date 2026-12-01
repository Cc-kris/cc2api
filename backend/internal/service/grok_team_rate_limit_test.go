//go:build unit

package service

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

var grokTeamRateLimitTestSeq atomic.Int64

func uniqueGrokTeamForTest(prefix string) string {
	return fmt.Sprintf("%s-%d-%d", prefix, time.Now().UnixNano(), grokTeamRateLimitTestSeq.Add(1))
}

func grokTeamRateLimitTestAccount(id int64, team string) *Account {
	account := &Account{
		ID: id, Platform: PlatformGrok, Type: AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "synthetic-access-token"},
	}
	if team != "" {
		account.Credentials["team_id"] = team
	}
	return account
}

func expireGrokTeamRateLimitForTest(t *testing.T, team, model string) {
	t.Helper()
	key := grokTeamModelRateLimitKey(grokTeamFingerprint(team), model)
	globalGrokTeamModelRateLimits.mu.Lock()
	defer globalGrokTeamModelRateLimits.mu.Unlock()
	globalGrokTeamModelRateLimits.items[key] = grokTeamModelRateLimit{Until: time.Now().Add(-time.Second)}
}

func TestGrokTeamModelRateLimitMarksAndFiltersSiblings(t *testing.T) {
	team := uniqueGrokTeamForTest("team-test")
	a1 := grokTeamRateLimitTestAccount(101, team)
	a2 := grokTeamRateLimitTestAccount(102, team)
	other := grokTeamRateLimitTestAccount(103, team+"-other")
	noTeam := grokTeamRateLimitTestAccount(104, "")

	now := time.Now()
	markGrokTeamModelRateLimit(a1, "grok-4.5", now.Add(5*time.Minute))

	require.True(t, isGrokTeamModelRateLimited(a1, "grok-4.5", now))
	require.True(t, isGrokTeamModelRateLimited(a2, "grok-4.5", now), "sibling with same team must cool")
	require.False(t, isGrokTeamModelRateLimited(a2, "grok-4.3", now), "another model of the same team stays pickable")
	require.False(t, isGrokTeamModelRateLimited(other, "grok-4.5", now), "another team stays pickable")
	require.False(t, isGrokTeamModelRateLimited(noTeam, "grok-4.5", now), "accounts without team_id stay pickable")

	filtered := filterGrokTeamModelRateLimitedAccounts([]Account{*a1, *a2, *other, *noTeam}, "grok-4.5", now)
	require.Len(t, filtered, 2)
	ids := []int64{filtered[0].ID, filtered[1].ID}
	require.Contains(t, ids, int64(103))
	require.Contains(t, ids, int64(104))

	// The same candidate set survives untouched for a sibling model.
	require.Len(t, filterGrokTeamModelRateLimitedAccounts([]Account{*a1, *a2, *other, *noTeam}, "grok-4.3", now), 4)
}

func TestGrokTeamModelRateLimitExpires(t *testing.T) {
	team := uniqueGrokTeamForTest("team-expire")
	a := grokTeamRateLimitTestAccount(201, team)

	// An already-expired until is clamped to the default TTL instead of being
	// stored as a no-op.
	markGrokTeamModelRateLimit(a, "grok-4.5", time.Now().Add(-time.Minute))
	require.True(t, isGrokTeamModelRateLimited(a, "grok-4.5", time.Now()))

	// Once the window passes the read drops the entry and the team is pickable
	// again, without waiting on wall clock.
	expireGrokTeamRateLimitForTest(t, team, "grok-4.5")
	require.False(t, isGrokTeamModelRateLimited(a, "grok-4.5", time.Now()))
	require.False(t, isGrokTeamModelRateLimited(a, "grok-4.5", time.Now()), "expired entry is pruned")

	// Filtering an all-cooled candidate set yields nil so callers report no
	// capacity rather than returning an empty-but-present slice.
	markGrokTeamModelRateLimit(a, "grok-4.5", time.Now().Add(time.Hour))
	require.Nil(t, filterGrokTeamModelRateLimitedAccounts([]Account{*a}, "grok-4.5", time.Now()))
	require.Empty(t, filterGrokTeamModelRateLimitedAccounts(nil, "grok-4.5", time.Now()))
}

func TestGrokTeamModelRateLimitFilterUsesMappedUpstreamModel(t *testing.T) {
	now := time.Now()
	account := &Account{
		ID:       301,
		Platform: PlatformGrok,
		Type:     AccountTypeOAuth,
		Credentials: map[string]any{
			"team_id":       uniqueGrokTeamForTest("team-mapped"),
			"model_mapping": map[string]any{"gpt-5": "grok-4.5", "gpt-4.8": "grok-4.3"},
		},
	}
	markGrokTeamModelRateLimit(account, "grok-4.5", now.Add(time.Hour))

	require.Empty(t, filterGrokTeamModelRateLimitedAccounts([]Account{*account}, "gpt-5", now))
	// The client-visible sibling alias resolves to another upstream model.
	require.Len(t, filterGrokTeamModelRateLimitedAccounts([]Account{*account}, "gpt-4.8", now), 1)
}

func TestGrokTeamModelRateLimitClampsAndIgnoresIneligibleAccounts(t *testing.T) {
	now := time.Now()
	team := uniqueGrokTeamForTest("team-clamp")
	account := grokTeamRateLimitTestAccount(401, team)

	// A future reset past the cap is clamped to one hour.
	markGrokTeamModelRateLimit(account, "grok-4.5", now.Add(5*time.Hour))
	require.True(t, isGrokTeamModelRateLimited(account, "grok-4.5", now.Add(59*time.Minute)))
	require.False(t, isGrokTeamModelRateLimited(account, "grok-4.5", now.Add(61*time.Minute)))

	// A later observation never shortens an existing longer window. Use a fresh
	// team because the cap assertion above already pruned the expired entry.
	long := grokTeamRateLimitTestAccount(404, uniqueGrokTeamForTest("team-long"))
	markGrokTeamModelRateLimit(long, "grok-4.5", now.Add(30*time.Minute))
	markGrokTeamModelRateLimit(long, "grok-4.5", now.Add(2*time.Minute))
	require.True(t, isGrokTeamModelRateLimited(long, "grok-4.5", now.Add(20*time.Minute)))

	// Empty team, empty model, API-key (pool) accounts and nil accounts never
	// enter the overlay: team fan-out is a Grok OAuth concept only.
	noTeam := grokTeamRateLimitTestAccount(402, "")
	markGrokTeamModelRateLimit(noTeam, "grok-4.5", now.Add(time.Hour))
	require.False(t, isGrokTeamModelRateLimited(noTeam, "grok-4.5", now))

	markGrokTeamModelRateLimit(account, "   ", now.Add(time.Hour))
	require.False(t, isGrokTeamModelRateLimited(account, "", now))

	poolTeam := uniqueGrokTeamForTest("team-pool")
	pool := &Account{
		ID: 403, Platform: PlatformGrok, Type: AccountTypeAPIKey,
		Credentials: map[string]any{"team_id": poolTeam},
	}
	markGrokTeamModelRateLimit(pool, "grok-4.5", now.Add(time.Hour))
	require.False(t, isGrokTeamModelRateLimited(pool, "grok-4.5", now))
	require.False(t, isGrokTeamModelRateLimited(nil, "grok-4.5", now))

	// A zero until is a no-op (upstream parity): it carries no window evidence,
	// so it must not install a mark that the caller never asked for.
	markGrokTeamModelRateLimit(account, "grok-4.3", time.Time{})
	require.False(t, isGrokTeamModelRateLimited(account, "grok-4.3", now))
}

func TestGrokTeamRateLimitResolveUntil(t *testing.T) {
	now := time.Now()
	require.True(t, now.Add(5*time.Minute).Equal(resolveGrokTeamRateLimitUntil(now.Add(5*time.Minute), now)))
	require.True(t, now.Add(grokTeamRateLimitDefaultTTL).Equal(resolveGrokTeamRateLimitUntil(now.Add(5*time.Second), now)))
	require.True(t, now.Add(grokTeamRateLimitDefaultTTL).Equal(resolveGrokTeamRateLimitUntil(time.Time{}, now)))
	require.True(t, now.Add(grokTeamRateLimitMaxTTL).Equal(resolveGrokTeamRateLimitUntil(now.Add(3*time.Hour), now)))
}
