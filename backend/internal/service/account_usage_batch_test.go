//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/usagestats"
	"github.com/stretchr/testify/require"
)

type batchUsageAccountRepo struct {
	AccountRepository
	accounts []*Account
	mu       sync.Mutex
	loads    [][]int64
}

func (r *batchUsageAccountRepo) GetByIDs(_ context.Context, ids []int64) ([]*Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loads = append(r.loads, append([]int64(nil), ids...))
	return r.accounts, nil
}

type batchUsageWindowRepo struct {
	UsageLogRepository
	start             chan int64
	release           <-chan struct{}
	mu                sync.Mutex
	calls             map[int64]int
	active, maxActive int
}

func (r *batchUsageWindowRepo) GetAccountWindowStats(ctx context.Context, id int64, _ time.Time) (*usagestats.AccountStats, error) {
	r.mu.Lock()
	r.calls[id]++
	r.active++
	r.maxActive = max(r.active, r.maxActive)
	r.mu.Unlock()
	defer func() { r.mu.Lock(); r.active--; r.mu.Unlock() }()
	r.start <- id
	select {
	case <-r.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if id == 7 {
		return nil, errors.New("private fixture provider detail")
	}
	return &usagestats.AccountStats{Tokens: id}, nil
}

func TestGetAccountUsageBatchBoundedAndPartial(t *testing.T) {
	accounts := &batchUsageAccountRepo{}
	for id := int64(1); id <= 9; id++ {
		accounts.accounts = append(accounts.accounts, &Account{ID: id, Platform: PlatformOllama})
	}
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	local := &batchUsageWindowRepo{start: make(chan int64, 10), release: release, calls: make(map[int64]int)}
	svc := &AccountUsageService{accountRepo: accounts, usageLogRepo: local}
	type result struct {
		usage    map[int64]*UsageInfo
		failures map[int64]string
		err      error
	}
	out := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		usage, failures, err := svc.GetUsageBatch(ctx, []int64{1, 2, 2, 3, 4, 5, 6, 7, 8, 10, 0}, false)
		out <- result{usage, failures, err}
	}()
	for range accountUsageBatchWorkers {
		select {
		case <-local.start:
		case <-ctx.Done():
			t.Fatal("workers did not start")
		}
	}
	select {
	case id := <-local.start:
		t.Fatalf("account %d started without a free slot", id)
	default:
	}
	unblock()
	var got result
	select {
	case got = <-out:
	case <-ctx.Done():
		t.Fatal("batch did not finish")
	}
	require.NoError(t, got.err)
	require.Len(t, got.usage, 7)
	require.EqualValues(t, 2, got.usage[2].FiveHour.WindowStats.Tokens)
	require.Equal(t, map[int64]string{7: "account usage unavailable", 10: "account not found", 0: "invalid account ID"}, got.failures)
	require.Equal(t, [][]int64{{1, 2, 3, 4, 5, 6, 7, 8, 10}}, accounts.loads)
	require.Equal(t, accountUsageBatchWorkers, local.maxActive)
	require.Equal(t, 1, local.calls[2])
	require.NotContains(t, local.calls, int64(9))
	require.NotContains(t, local.calls, int64(10))
}

func TestGetAccountUsageBatchSharesWorkerCapAcrossCalls(t *testing.T) {
	const wantCap = 6
	originalSlots := accountUsageBatchSlots
	require.Equal(t, wantCap, cap(originalSlots))
	t.Cleanup(func() { accountUsageBatchSlots = originalSlots })

	synctest.Test(t, func(t *testing.T) {
		// Keep the same process-wide semaphore, allocated in the bubble so
		// waiting for a slot is visible to synctest. Do not parallelize this test.
		accountUsageBatchSlots = make(chan struct{}, cap(originalSlots))
		first := []int64{1, 2, 3, 4, 5, 6}
		second := []int64{11, 12, 13, 14, 15, 16}
		accounts := &batchUsageAccountRepo{}
		for _, ids := range [][]int64{first, second} {
			for _, id := range ids {
				accounts.accounts = append(accounts.accounts, &Account{ID: id, Platform: PlatformOllama})
			}
		}
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		defer unblock()
		local := &batchUsageWindowRepo{start: make(chan int64, len(accounts.accounts)), release: release, calls: make(map[int64]int)}
		svc := &AccountUsageService{accountRepo: accounts, usageLogRepo: local}
		type result struct {
			usage    map[int64]*UsageInfo
			failures map[int64]string
			err      error
		}
		startBatch := func(ids []int64) <-chan result {
			out := make(chan result, 1)
			go func() {
				usage, failures, err := svc.GetUsageBatch(t.Context(), ids, false)
				out <- result{usage, failures, err}
			}()
			return out
		}
		firstDone := startBatch(first)
		synctest.Wait()
		require.Len(t, local.start, wantCap)
		secondDone := startBatch(second)
		synctest.Wait()
		require.Equal(t, [][]int64{first, second}, accounts.loads, "both batches reached the repository")
		require.Len(t, local.start, wantCap, "a second batch must wait for the first batch's slots")

		unblock()
		for i, out := range []<-chan result{firstDone, secondDone} {
			got := <-out
			require.NoError(t, got.err)
			require.Empty(t, got.failures)
			ids := [][]int64{first, second}[i]
			require.Len(t, got.usage, len(ids))
			for _, id := range ids {
				require.Contains(t, got.usage, id)
			}
		}
		require.Equal(t, wantCap, local.maxActive)
	})
}

func TestGetAccountUsageBatchGrokUsesLoadedAccountWithoutPersisting(t *testing.T) {
	account := healthyGrokQuotaOAuthAccount(11)
	// The embedded repo is nil: a redundant GetByID or a usage write fails the test.
	repo := &batchUsageAccountRepo{accounts: []*Account{account}}
	usagePercent := 20.0
	upstream := &grokHybridUpstream{weeklyUsagePercent: &usagePercent}
	svc := &AccountUsageService{
		accountRepo:      repo,
		grokQuotaFetcher: NewGrokQuotaFetcher(),
		grokQuotaService: NewGrokQuotaService(repo, nil, NewGrokTokenProvider(repo, nil), upstream, nil),
	}
	usage, failures, err := svc.GetUsageBatch(context.Background(), []int64{11, 11}, true)
	require.NoError(t, err)
	require.Empty(t, failures)
	require.NotNil(t, usage[11].GrokBilling)
	require.Equal(t, usagePercent, *usage[11].GrokBilling.UsagePercent)
	require.Empty(t, account.Extra)
	require.Equal(t, [][]int64{{11}}, repo.loads)
	requests, _ := upstream.snapshot()
	require.Len(t, requests, 2)
	for _, req := range requests {
		require.Equal(t, "GET", req.Method)
		require.True(t, HTTPUpstreamRedirectsDisabled(req.Context()))
	}
}

func TestGetAccountUsageBatchGrokProjectsUpdatedCanonicalSnapshot(t *testing.T) {
	const id int64 = 31
	const firstAt = "2026-11-19T12:00:00Z"
	const nextAt = "2026-11-19T12:05:00Z"
	snapshot := func(tier, at string, remaining int64) map[string]any {
		return map[string]any{
			"subscription_tier": tier,
			"updated_at":        at,
			"requests":          map[string]any{"limit": int64(100), "remaining": remaining},
		}
	}
	account := &Account{ID: id, Platform: PlatformGrok, Type: AccountTypeOAuth, Extra: map[string]any{
		"grok_usage_snapshot": snapshot("supergrok", firstAt, 70),
		"grok_quota_snapshot": snapshot("free", nextAt, 1), // Stale legacy value despite its later timestamp.
	}}
	// Feed only persisted data through a fake repository; there is no probe client or token.
	repo := &batchUsageAccountRepo{accounts: []*Account{account}}
	svc := &AccountUsageService{accountRepo: repo, grokQuotaFetcher: NewGrokQuotaFetcher()}
	project := func() *UsageInfo {
		usage, failures, err := svc.GetUsageBatch(context.Background(), []int64{id}, false)
		require.NoError(t, err)
		require.Empty(t, failures)
		require.NotNil(t, usage[id])
		require.NotNil(t, usage[id].GrokRequestQuota)
		require.NotNil(t, usage[id].GrokRequestQuota.Remaining)
		return usage[id]
	}
	assertProjection := func(usage *UsageInfo, tier, at string, remaining int64) {
		require.Equal(t, "passive", usage.Source)
		require.Equal(t, "observed", usage.GrokQuotaSnapshotState)
		require.Equal(t, tier, usage.SubscriptionTier)
		require.Equal(t, at, usage.UpdatedAt.Format(time.RFC3339))
		require.Equal(t, remaining, *usage.GrokRequestQuota.Remaining)
	}

	first := project()
	assertProjection(first, "supergrok", firstAt, 70)
	account.Extra["grok_usage_snapshot"] = snapshot("supergrok_heavy", nextAt, 55)
	next := project()
	assertProjection(next, "supergrok_heavy", nextAt, 55)
	assertProjection(first, "supergrok", firstAt, 70)
	require.Equal(t, [][]int64{{id}, {id}}, repo.loads)
}

func TestGetAccountUsageBatchAnthropicRemainsPassive(t *testing.T) {
	for _, force := range []bool{false, true} {
		account := &Account{ID: 21, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Extra: map[string]any{
			"session_window_utilization":   0.23,
			"passive_usage_7d_utilization": 0.42,
			"passive_usage_sampled_at":     "2026-11-19T12:00:00Z",
		}}
		repo := &batchUsageAccountRepo{accounts: []*Account{account}}
		// Only local window stats are cached; no provider client or write-capable repo is installed.
		cache := NewUsageCache()
		cache.windowStatsCache.Store(account.ID, &windowStatsCache{stats: &WindowStats{}, timestamp: time.Now()})
		svc := &AccountUsageService{accountRepo: repo, cache: cache}
		usage, failures, err := svc.GetUsageBatch(context.Background(), []int64{21}, force)
		require.NoError(t, err)
		require.Empty(t, failures)
		require.Equal(t, "passive", usage[21].Source)
		require.InDelta(t, 42, usage[21].SevenDay.Utilization, 0.001)
		require.Equal(t, "2026-11-19T12:00:00Z", usage[21].UpdatedAt.Format(time.RFC3339))
		require.Equal(t, [][]int64{{21}}, repo.loads)
	}
}

func TestGetAccountUsageBatchLimitAndCancellation(t *testing.T) {
	repo := &batchUsageAccountRepo{}
	svc := &AccountUsageService{accountRepo: repo}
	_, _, err := svc.GetUsageBatch(context.Background(), make([]int64, MaxAccountUsageBatchIDs+1), false)
	require.ErrorIs(t, err, errAccountUsageBatchLimit)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err = svc.GetUsageBatch(ctx, []int64{1}, false)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, repo.loads)
	usage, failures, err := svc.GetUsageBatch(context.Background(), nil, false)
	require.NoError(t, err)
	require.Equal(t, map[int64]*UsageInfo{}, usage)
	require.Equal(t, map[int64]string{}, failures)
}
