package service

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

type t69SchedulerQuotaRepo struct {
	AccountRepository
	listed    []Account
	fresh     *Account
	reloadErr error
	loadedIDs []int64
}

func (r *t69SchedulerQuotaRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, _ int64, _ string) ([]Account, error) {
	return r.listed, nil
}

func (r *t69SchedulerQuotaRepo) GetByID(_ context.Context, id int64) (*Account, error) {
	r.loadedIDs = append(r.loadedIDs, id)
	if r.reloadErr != nil {
		return nil, r.reloadErr
	}
	return r.fresh, nil
}

type t69SchedulerQuotaFetcher struct {
	accountKey string
	calls      int
}

func (f *t69SchedulerQuotaFetcher) FetchQuota(_ context.Context, account *Account) (*CNProviderQuotaSnapshot, error) {
	f.calls++
	f.accountKey = account.GetOpenAIApiKey()
	remaining := 1.0
	return &CNProviderQuotaSnapshot{State: "fresh", Remaining: &remaining}, nil
}

func TestV09T69SchedulerReloadsAccountByIDBeforeQuotaFetch(t *testing.T) {
	listed := Account{
		ID: 1, Platform: PlatformKimi, Type: AccountTypeAPIKey, Status: StatusActive,
		Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "old-key"},
	}
	fresh := listed
	fresh.Credentials = map[string]any{"api_key": "new-key"}
	repo := &t69SchedulerQuotaRepo{listed: []Account{listed}, fresh: &fresh}
	fetcher := &t69SchedulerQuotaFetcher{}
	groupID := int64(7)
	gateway := &OpenAIGatewayService{
		accountRepo:    repo,
		cnQuotaService: NewCNProviderQuotaService(nil, fetcher),
	}

	selection, _, err := gateway.selectCompatiblePlatformAccount(
		context.Background(), &groupID, "", "kimi-k2", nil, OpenAIEndpointCapabilityChatCompletions, PlatformKimi,
	)
	require.NoError(t, err)
	require.NotNil(t, selection)
	require.Equal(t, "new-key", fetcher.accountKey)
	_, _, err = gateway.selectCompatiblePlatformAccount(context.Background(), &groupID, "", "kimi-k2", nil, OpenAIEndpointCapabilityChatCompletions, PlatformKimi)
	require.NoError(t, err)
	require.Equal(t, []int64{listed.ID}, repo.loadedIDs)
	require.Equal(t, 1, fetcher.calls)
	delete(gateway.cnQuotaService.cache, listed.ID)
	fresh.Credentials["api_key"] = "rotated-key"
	_, _, err = gateway.selectCompatiblePlatformAccount(context.Background(), &groupID, "", "kimi-k2", nil, OpenAIEndpointCapabilityChatCompletions, PlatformKimi)
	require.NoError(t, err)
	require.Equal(t, []int64{listed.ID, listed.ID}, repo.loadedIDs)
	require.Equal(t, "rotated-key", fetcher.accountKey)
}

func TestV09T69SchedulerSkipsStaleCandidateWhenQuotaReloadFails(t *testing.T) {
	listed := Account{
		ID: 2, Platform: PlatformKimi, Type: AccountTypeAPIKey, Status: StatusActive,
		Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "old-key"},
	}
	repo := &t69SchedulerQuotaRepo{listed: []Account{listed}, reloadErr: errors.New("database unavailable")}
	fetcher := &t69SchedulerQuotaFetcher{}
	groupID := int64(7)
	gateway := &OpenAIGatewayService{
		accountRepo:    repo,
		cnQuotaService: NewCNProviderQuotaService(nil, fetcher),
	}

	_, _, err := gateway.selectCompatiblePlatformAccount(
		context.Background(), &groupID, "", "kimi-k2", nil, OpenAIEndpointCapabilityChatCompletions, PlatformKimi,
	)
	require.ErrorIs(t, err, ErrNoAvailableAccounts)
	require.Zero(t, fetcher.calls)
	require.Equal(t, []int64{listed.ID}, repo.loadedIDs)
}

func TestV09T69SchedulerWaitsForMonitorThenReloads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		old := &Account{ID: 13, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "old"}}
		fresh := *old
		fresh.Credentials = map[string]any{"api_key": "rotated"}
		repo := &t69SchedulerQuotaRepo{fresh: &fresh}
		spy := &t69QuotaSpy{block: make(chan struct{})}
		quota := NewCNProviderQuotaService(nil, spy)
		ctx := context.Background()
		var wg sync.WaitGroup
		wg.Go(func() {
			_, err := NewCNProviderBalanceService(quota).QueryBalanceForAccount(ctx, old)
			if err != nil {
				t.Error(err)
			}
		})
		synctest.Wait()
		wg.Go(func() {
			_, err := quota.getSnapshot(ctx, old, cnQuotaLookup{reload: repo})
			if err != nil {
				t.Error(err)
			}
		})
		synctest.Wait()
		require.Same(t, old, spy.seen.Load())
		close(spy.block)
		wg.Wait()
		require.Equal(t, []int64{old.ID}, repo.loadedIDs)
		require.Equal(t, int32(2), spy.calls.Load())
		require.Same(t, &fresh, spy.seen.Load())
	})
}
