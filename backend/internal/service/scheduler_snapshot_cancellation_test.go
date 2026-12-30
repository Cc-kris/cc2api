package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

type schedulerCancellationCache struct {
	SchedulerCache
	cancelOnGetSnapshot bool
	cancelOnToken       bool
	cancelOnGetAccount  bool
	cancel              context.CancelFunc

	getSnapshotCalls int
	tokenCaptures    int
	setSnapshotCalls int
	getAccountCalls  int
}

func (c *schedulerCancellationCache) GetSnapshot(ctx context.Context, _ SchedulerBucket) ([]*Account, bool, error) {
	c.getSnapshotCalls++
	if c.cancelOnGetSnapshot && c.cancel != nil {
		c.cancel()
		return nil, false, ctx.Err()
	}
	return nil, false, nil
}

func (c *schedulerCancellationCache) CaptureBucketWriteToken(ctx context.Context, bucket SchedulerBucket) (SchedulerBucketWriteToken, error) {
	c.tokenCaptures++
	if c.cancelOnToken && c.cancel != nil {
		c.cancel()
		return SchedulerBucketWriteToken{}, ctx.Err()
	}
	return SchedulerBucketWriteToken{Bucket: bucket, Epoch: 1}, nil
}

func (c *schedulerCancellationCache) SetSnapshot(_ context.Context, _ SchedulerBucket, _ SchedulerBucketWriteToken, _ []Account) error {
	c.setSnapshotCalls++
	return nil
}

func (c *schedulerCancellationCache) GetAccount(ctx context.Context, _ int64) (*Account, error) {
	c.getAccountCalls++
	if c.cancelOnGetAccount && c.cancel != nil {
		c.cancel()
		return nil, ctx.Err()
	}
	return nil, nil
}

type schedulerCancellationAccountRepo struct {
	AccountRepository
	cancelOnList bool
	cancel       context.CancelFunc
	listAccounts []Account
	listCalls    int
	getByIDCalls int
}

func (r *schedulerCancellationAccountRepo) ListSchedulableUngroupedByPlatform(ctx context.Context, _ string) ([]Account, error) {
	r.listCalls++
	if r.cancelOnList && r.cancel != nil {
		r.cancel()
		return r.listAccounts, nil
	}
	return nil, ctx.Err()
}

func (r *schedulerCancellationAccountRepo) GetByID(ctx context.Context, _ int64) (*Account, error) {
	r.getByIDCalls++
	return nil, ctx.Err()
}

func TestSchedulerSnapshotListStopsAfterRequestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cache := &schedulerCancellationCache{cancelOnGetSnapshot: true, cancel: cancel}
	repo := &schedulerCancellationAccountRepo{}
	svc := NewSchedulerSnapshotService(cache, nil, repo, nil, nil)

	accounts, useMixed, err := svc.ListSchedulableAccounts(ctx, nil, PlatformOpenAI, false)

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, accounts)
	require.False(t, useMixed)
	require.Zero(t, cache.tokenCaptures, "canceled requests must not capture a cache publish token")
	require.Zero(t, repo.listCalls, "canceled requests must not fall back to the database")
	require.Zero(t, cache.setSnapshotCalls, "canceled requests must not publish snapshots")
}

func TestSchedulerSnapshotListStopsAfterTokenCaptureCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cache := &schedulerCancellationCache{cancelOnToken: true, cancel: cancel}
	repo := &schedulerCancellationAccountRepo{}
	svc := NewSchedulerSnapshotService(cache, nil, repo, nil, nil)

	accounts, useMixed, err := svc.ListSchedulableAccounts(ctx, nil, PlatformOpenAI, false)

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, accounts)
	require.False(t, useMixed)
	require.Equal(t, 1, cache.tokenCaptures)
	require.Zero(t, repo.listCalls, "canceled requests must not fall back to the database after token capture")
	require.Zero(t, cache.setSnapshotCalls, "canceled requests must not publish snapshots")
}

func TestSchedulerSnapshotListStopsBeforePublishAfterDBCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cache := &schedulerCancellationCache{}
	repo := &schedulerCancellationAccountRepo{
		cancelOnList: true,
		cancel:       cancel,
		listAccounts: []Account{{ID: 1, Platform: PlatformOpenAI}},
	}
	svc := NewSchedulerSnapshotService(cache, nil, repo, nil, nil)

	accounts, useMixed, err := svc.ListSchedulableAccounts(ctx, nil, PlatformOpenAI, false)

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, accounts)
	require.False(t, useMixed)
	require.Equal(t, 1, repo.listCalls)
	require.Zero(t, cache.setSnapshotCalls, "canceled requests must not publish stale DB results to cache")
}

func TestSchedulerSnapshotListPreCanceledSkipsCacheAndDB(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cache := &schedulerCancellationCache{}
	repo := &schedulerCancellationAccountRepo{}
	svc := NewSchedulerSnapshotService(cache, nil, repo, nil, nil)

	accounts, useMixed, err := svc.ListSchedulableAccounts(ctx, nil, PlatformOpenAI, false)

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, accounts)
	require.False(t, useMixed)
	require.Zero(t, cache.getSnapshotCalls)
	require.Zero(t, cache.tokenCaptures)
	require.Zero(t, repo.listCalls)
	require.Zero(t, cache.setSnapshotCalls)
}

func TestSchedulerSnapshotGetAccountStopsAfterRequestCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cache := &schedulerCancellationCache{cancelOnGetAccount: true, cancel: cancel}
	repo := &schedulerCancellationAccountRepo{}
	svc := NewSchedulerSnapshotService(cache, nil, repo, nil, nil)

	account, err := svc.GetAccount(ctx, 42)

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, account)
	require.Zero(t, repo.getByIDCalls, "canceled requests must not fall back to the database")
}

func TestSchedulerSnapshotGetAccountPreCanceledSkipsCacheAndDB(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cache := &schedulerCancellationCache{}
	repo := &schedulerCancellationAccountRepo{}
	svc := NewSchedulerSnapshotService(cache, nil, repo, nil, nil)

	account, err := svc.GetAccount(ctx, 42)

	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, account)
	require.Zero(t, cache.getAccountCalls)
	require.Zero(t, repo.getByIDCalls)
}
