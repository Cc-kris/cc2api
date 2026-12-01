//go:build unit

package service

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

func grokFreeQuotaSelectionAccount(id int64, priority int, plan string) Account {
	account := Account{
		ID: id, Name: "grok-oauth", Platform: PlatformGrok, Type: AccountTypeOAuth,
		Status: StatusActive, Schedulable: true, Concurrency: 1, Priority: priority,
		Credentials: map[string]any{"access_token": "synthetic-access-token", "plan_type": plan},
	}
	account.PrepareSharedSnapshot()
	return account
}

// selectGrokFreeQuotaTestAccount runs the real compatible-platform selection and
// returns the chosen account ID, or ErrNoAvailableAccounts as the error.
func selectGrokFreeQuotaTestAccount(t *testing.T, gateway *OpenAIGatewayService) (int64, error) {
	t.Helper()
	groupID := int64(9)
	selected, _, err := gateway.selectCompatiblePlatformAccount(context.Background(), &groupID, "", "grok-4.6", nil, OpenAIEndpointCapabilityResponses, PlatformGrok)
	if err != nil {
		return 0, err
	}
	defer func() {
		if selected.ReleaseFunc != nil {
			selected.ReleaseFunc()
		}
	}()
	return selected.Account.ID, nil
}

func TestGrokFreeQuotaGateSelectionSkipsBlockedFreeOAuthAccount(t *testing.T) {
	free := grokFreeQuotaSelectionAccount(1, 1, "free")
	paid := grokFreeQuotaSelectionAccount(2, 2, "super")
	repo := &mockAccountRepoForPlatform{
		accounts:     []Account{free, paid},
		accountsByID: map[int64]*Account{1: &free, 2: &paid},
	}
	usage := grokFreeQuotaStatsFixture{load: func(_ context.Context, ids []int64, _ time.Time) (map[int64]*usagestats.AccountStats, error) {
		return map[int64]*usagestats.AccountStats{1: {Tokens: 475_000}, 2: {Tokens: 9_000_000}}, nil
	}}
	gateway := &OpenAIGatewayService{accountRepo: repo, usageLogRepo: usage, cfg: grokFreeQuotaTestConfig(60)}

	// The first selection fails open for the free account and starts an async refresh.
	id, err := selectGrokFreeQuotaTestAccount(t, gateway)
	require.NoError(t, err)
	require.Equal(t, free.ID, id, "the cold gate must not change the initial selection")

	// Retry until the refreshed entry blocks it, then the paid account must be the only candidate.
	deadline := time.Now().Add(3 * time.Second)
	for {
		id, err := selectGrokFreeQuotaTestAccount(t, gateway)
		require.NoError(t, err)
		if id == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("free account was not blocked at selection before the deadline, last selected id=%d", id)
		}
		time.Sleep(time.Millisecond)
	}
	for range 3 {
		id, err := selectGrokFreeQuotaTestAccount(t, gateway)
		require.NoError(t, err)
		require.Equal(t, int64(2), id, "blocked free OAuth account must not be selected")
	}
}

func TestGrokFreeQuotaGateSelectionReturnsNoAccountWhenOnlyFreeBlocked(t *testing.T) {
	free := grokFreeQuotaSelectionAccount(1, 1, "free")
	repo := &mockAccountRepoForPlatform{
		accounts:     []Account{free},
		accountsByID: map[int64]*Account{1: &free},
	}
	usage := grokFreeQuotaStatsFixture{load: func(_ context.Context, _ []int64, _ time.Time) (map[int64]*usagestats.AccountStats, error) {
		return map[int64]*usagestats.AccountStats{1: {Tokens: 475_000}}, nil
	}}
	gateway := &OpenAIGatewayService{accountRepo: repo, usageLogRepo: usage, cfg: grokFreeQuotaTestConfig(60)}

	deadline := time.Now().Add(time.Second)
	for {
		id, err := selectGrokFreeQuotaTestAccount(t, gateway)
		if err != nil {
			require.ErrorIs(t, err, ErrNoAvailableAccounts)
			break
		}
		require.Equal(t, int64(1), id)
		if time.Now().After(deadline) {
			t.Fatal("the only free account was not blocked before the deadline")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGrokFreeQuotaGateSelectionReadmitsFreeAccountAfterWindowDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		free := grokFreeQuotaSelectionAccount(1, 1, "free")
		paid := grokFreeQuotaSelectionAccount(2, 2, "super")
		repo := &mockAccountRepoForPlatform{
			accounts:     []Account{free, paid},
			accountsByID: map[int64]*Account{1: &free, 2: &paid},
		}
		usage := grokFreeQuotaStatsFixture{load: func(_ context.Context, _ []int64, _ time.Time) (map[int64]*usagestats.AccountStats, error) {
			return map[int64]*usagestats.AccountStats{1: {Tokens: 1_000}}, nil
		}}
		gateway := &OpenAIGatewayService{accountRepo: repo, usageLogRepo: usage, cfg: grokFreeQuotaTestConfig(60)}
		gateway.grokFreeQuota.entries = map[int64]grokFreeQuotaGateEntry{
			free.ID: {tokens: 475_000, known: true, checkedAt: time.Now()},
		}

		id, err := selectGrokFreeQuotaTestAccount(t, gateway)
		require.NoError(t, err)
		require.Equal(t, paid.ID, id, "a fresh entry at the threshold must block Free")

		time.Sleep(61 * time.Second) // Advance only the bubble's clock beyond the cache TTL.
		id, err = selectGrokFreeQuotaTestAccount(t, gateway)
		require.NoError(t, err)
		require.Equal(t, free.ID, id, "the stale blocked entry must fail open")

		synctest.Wait()
		entry, ok := gateway.grokFreeQuota.entries[free.ID]
		require.True(t, ok && entry.known)
		require.EqualValues(t, 1_000, entry.tokens, "refresh must observe the lower rolling usage")
		id, err = selectGrokFreeQuotaTestAccount(t, gateway)
		require.NoError(t, err)
		require.Equal(t, free.ID, id, "Free must remain eligible after the refresh")
	})
}
