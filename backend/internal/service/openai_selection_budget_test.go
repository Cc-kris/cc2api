//go:build unit

package service

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type openAISelectionRecheckCache struct {
	ConcurrencyCache
	mu       sync.Mutex
	acquires []int
	events   []string
	releases int
	slots    int
	rejectAt int
}

func (c *openAISelectionRecheckCache) AcquireAccountSlot(_ context.Context, _ int64, maxConcurrency int, _ string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.acquires = append(c.acquires, maxConcurrency)
	c.events = append(c.events, fmt.Sprintf("acquire:%d", maxConcurrency))
	if len(c.acquires) == c.rejectAt {
		return false, nil
	}
	c.slots++
	return true, nil
}

func (c *openAISelectionRecheckCache) ReleaseAccountSlot(context.Context, int64, string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releases++
	c.events = append(c.events, "release")
	c.slots--
	return nil
}

func openAIRecheckAccount(concurrency int) Account {
	return Account{
		ID: 99, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Status: StatusActive, Schedulable: true, Concurrency: concurrency,
	}
}

func ptrOpenAIRecheckAccount(concurrency int) *Account {
	account := openAIRecheckAccount(concurrency)
	return &account
}

func newOpenAIRecheckService(account Account, cache *openAISelectionRecheckCache) *OpenAIGatewayService {
	return &OpenAIGatewayService{
		accountRepo:        schedulerTestOpenAIAccountRepo{accounts: []Account{account}},
		cfg:                &config.Config{RunMode: config.RunModeSimple},
		concurrencyService: NewConcurrencyService(cache),
	}
}

func TestOpenAISchedulerConcurrencyChangeReacquiresUpdatedLimit(t *testing.T) {
	ctx := withOpenAISelectionBudget(context.Background())
	cache := &openAISelectionRecheckCache{}
	service := newOpenAIRecheckService(openAIRecheckAccount(7), cache)
	initial, err := service.tryAcquireAccountSlot(ctx, 99, 3)
	require.NoError(t, err)
	selection := &AccountSelectionResult{Account: ptrOpenAIRecheckAccount(3), Acquired: true, ReleaseFunc: initial.ReleaseFunc}

	confirmed, err := service.confirmOpenAISelection(ctx, OpenAIAccountScheduleRequest{}, selection)
	require.NoError(t, err)
	require.NotNil(t, confirmed)
	require.Equal(t, 7, confirmed.Account.Concurrency)
	require.Equal(t, []int{3, 7}, cache.acquires)
	require.Equal(t, []string{"acquire:3", "release", "acquire:7"}, cache.events)
	require.Equal(t, 1, cache.releases, "the old slot must be released before the caller receives the refreshed selection")
	require.Equal(t, 1, cache.slots, "the refreshed selection owns exactly one slot")
	confirmed.ReleaseFunc()
	require.Equal(t, 2, cache.releases)
	require.Zero(t, cache.slots)
}

func TestOpenAISchedulerConcurrencyChangeReacquireRejected(t *testing.T) {
	ctx := withOpenAISelectionBudget(context.Background())
	cache := &openAISelectionRecheckCache{rejectAt: 2}
	service := newOpenAIRecheckService(openAIRecheckAccount(2), cache)
	initial, err := service.tryAcquireAccountSlot(ctx, 99, 5)
	require.NoError(t, err)
	selection := &AccountSelectionResult{Account: ptrOpenAIRecheckAccount(5), Acquired: true, ReleaseFunc: initial.ReleaseFunc}

	confirmed, err := service.confirmOpenAISelection(ctx, OpenAIAccountScheduleRequest{}, selection)
	require.NoError(t, err)
	require.Nil(t, confirmed, "a candidate with no refreshed slot must not be returned")
	require.Equal(t, []int{5, 2}, cache.acquires)
	require.Equal(t, []string{"acquire:5", "release", "acquire:2"}, cache.events)
	require.Equal(t, 1, cache.releases)
	require.Zero(t, cache.slots, "the failed refresh must not leak the old slot")
	// Initial acquire and the changed-limit reacquire both count against the budget.
	for i := 0; i < openAISelectionAcquireBudget-2; i++ {
		require.NoError(t, reserveOpenAISelectionAttempt(ctx, false))
	}
	require.ErrorIs(t, reserveOpenAISelectionAttempt(ctx, false), errOpenAISelectionBudgetExhausted)
}

func TestOpenAISchedulerConcurrencyChangeRecheckRaceSafe(t *testing.T) {
	cache := &openAISelectionRecheckCache{}
	service := newOpenAIRecheckService(openAIRecheckAccount(9), cache)
	const callers = 12
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := withOpenAISelectionBudget(context.Background())
			initial, err := service.tryAcquireAccountSlot(ctx, 99, 4)
			if err != nil || initial == nil || !initial.Acquired {
				return
			}
			selection := &AccountSelectionResult{Account: ptrOpenAIRecheckAccount(4), Acquired: true, ReleaseFunc: initial.ReleaseFunc}
			confirmed, err := service.confirmOpenAISelection(ctx, OpenAIAccountScheduleRequest{}, selection)
			if err == nil && confirmed != nil && confirmed.ReleaseFunc != nil {
				confirmed.ReleaseFunc()
			}
		}()
	}
	wg.Wait()
	require.Len(t, cache.acquires, callers*2)
	require.Equal(t, callers*2, cache.releases)
	require.Zero(t, cache.slots)
}

func TestOpenAISelectionBudgetSharedAcrossContextPasses(t *testing.T) {
	ctx := withOpenAISelectionBudget(context.Background())
	firstPass := context.WithValue(ctx, struct{ pass string }{"size"}, 1)
	secondPass := withOpenAISelectionBudget(context.WithValue(ctx, struct{ pass string }{"quarantine"}, 2))

	var wg sync.WaitGroup
	var mu sync.Mutex
	var acquireErrors, recheckErrors []error
	for i := 0; i < openAISelectionAcquireBudget+8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx := firstPass
			if i%2 == 1 {
				ctx = secondPass
			}
			if err := reserveOpenAISelectionAttempt(ctx, false); err != nil {
				mu.Lock()
				acquireErrors = append(acquireErrors, err)
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	require.Len(t, acquireErrors, 8)
	for _, err := range acquireErrors {
		require.ErrorIs(t, err, errOpenAISelectionBudgetExhausted)
	}

	for i := 0; i < openAISelectionRecheckBudget+1; i++ {
		err := reserveOpenAISelectionAttempt(secondPass, true)
		if err != nil {
			recheckErrors = append(recheckErrors, err)
		}
	}
	require.Len(t, recheckErrors, 1)
	require.ErrorIs(t, recheckErrors[0], errOpenAISelectionBudgetExhausted)
	// Exhausting one counter does not consume or reset the other counter.
	require.ErrorIs(t, reserveOpenAISelectionAttempt(firstPass, false), errOpenAISelectionBudgetExhausted)
}
