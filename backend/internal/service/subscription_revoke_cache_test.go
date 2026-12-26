//go:build unit

package service

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type revokeCacheUserSubRepoStub struct {
	userSubRepoNoop

	sub            *UserSubscription
	deleted        bool
	getActiveCalls int
}

func (r *revokeCacheUserSubRepoStub) GetByID(_ context.Context, id int64) (*UserSubscription, error) {
	if r.sub == nil || r.sub.ID != id || r.deleted {
		return nil, ErrSubscriptionNotFound
	}
	cp := *r.sub
	return &cp, nil
}

func (r *revokeCacheUserSubRepoStub) Delete(_ context.Context, id int64) error {
	if r.sub == nil || r.sub.ID != id || r.deleted {
		return ErrSubscriptionNotFound
	}
	r.deleted = true
	return nil
}

func (r *revokeCacheUserSubRepoStub) GetActiveByUserIDAndGroupID(_ context.Context, userID, groupID int64) (*UserSubscription, error) {
	r.getActiveCalls++
	if r.deleted || r.sub == nil || r.sub.UserID != userID || r.sub.GroupID != groupID {
		return nil, ErrSubscriptionNotFound
	}
	cp := *r.sub
	return &cp, nil
}

type fakeSubInvalidationBillingCache struct {
	BillingCache

	mu              sync.Mutex
	invalidatedKeys []string
	publishedKeys   []string
	subscribers     []func(string)
	setSubCalls     atomic.Int64
}

func (f *fakeSubInvalidationBillingCache) GetSubscriptionCache(context.Context, int64, int64) (*SubscriptionCacheData, error) {
	return nil, errors.New("cache miss")
}

func (f *fakeSubInvalidationBillingCache) SetSubscriptionCache(context.Context, int64, int64, *SubscriptionCacheData) error {
	f.setSubCalls.Add(1)
	return nil
}

func (f *fakeSubInvalidationBillingCache) InvalidateSubscriptionCache(_ context.Context, userID, groupID int64) error {
	f.mu.Lock()
	f.invalidatedKeys = append(f.invalidatedKeys, subCacheKey(userID, groupID))
	f.mu.Unlock()
	return nil
}

func (f *fakeSubInvalidationBillingCache) PublishSubscriptionCacheInvalidation(_ context.Context, cacheKey string) error {
	f.mu.Lock()
	f.publishedKeys = append(f.publishedKeys, cacheKey)
	subs := append([]func(string){}, f.subscribers...)
	f.mu.Unlock()
	for _, fn := range subs {
		fn(cacheKey)
	}
	return nil
}

func (f *fakeSubInvalidationBillingCache) SubscribeSubscriptionCacheInvalidation(_ context.Context, handler func(cacheKey string)) error {
	f.mu.Lock()
	f.subscribers = append(f.subscribers, handler)
	f.mu.Unlock()
	return nil
}

func TestRevokeSubscription_InvalidatesL1CacheSynchronously(t *testing.T) {
	repo := &revokeCacheUserSubRepoStub{
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	svc := NewSubscriptionService(groupRepoNoop{}, repo, nil, nil, &config.Config{
		SubscriptionCache: config.SubscriptionCacheConfig{
			L1Size:       16,
			L1TTLSeconds: 60,
		},
	})
	t.Cleanup(svc.Stop)

	_, err := svc.GetActiveSubscription(context.Background(), 10, 20)
	require.NoError(t, err)
	svc.subCacheL1.Wait()
	require.Equal(t, 1, repo.getActiveCalls)

	err = svc.RevokeSubscription(context.Background(), 1)
	require.NoError(t, err)

	_, err = svc.GetActiveSubscription(context.Background(), 10, 20)
	require.ErrorIs(t, err, ErrSubscriptionNotFound)
	require.Equal(t, 2, repo.getActiveCalls, "撤销后应回源确认订阅已不存在，不能命中旧 L1")
}

func TestRevokeSubscription_PublishesCrossInstanceInvalidation(t *testing.T) {
	repo := &revokeCacheUserSubRepoStub{
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	billingCache := &fakeSubInvalidationBillingCache{}
	billingSvc := &BillingCacheService{cache: billingCache}
	cfg := &config.Config{
		SubscriptionCache: config.SubscriptionCacheConfig{
			L1Size:       16,
			L1TTLSeconds: 60,
		},
	}
	svcA := NewSubscriptionService(groupRepoNoop{}, repo, billingSvc, nil, cfg)
	t.Cleanup(svcA.Stop)
	svcB := NewSubscriptionService(groupRepoNoop{}, repo, billingSvc, nil, cfg)
	t.Cleanup(svcB.Stop)

	// Warm L1 cache on instance B.
	_, err := svcB.GetActiveSubscription(context.Background(), 10, 20)
	require.NoError(t, err)
	svcB.subCacheL1.Wait()
	require.Equal(t, 1, repo.getActiveCalls)

	// Revoke via instance A; cross-instance pubsub must evict instance B's L1 cache.
	require.NoError(t, svcA.RevokeSubscription(context.Background(), 1))
	require.Equal(t, []string{"sub:10:20"}, billingCache.invalidatedKeys)
	require.Equal(t, []string{"sub:10:20"}, billingCache.publishedKeys)

	_, err = svcB.GetActiveSubscription(context.Background(), 10, 20)
	require.ErrorIs(t, err, ErrSubscriptionNotFound)
	require.Equal(t, 2, repo.getActiveCalls)
}

type restoreUserSubRepoStub struct {
	userSubRepoNoop

	sub            *UserSubscription
	existsActive   bool
	restoreCalls   int
	restoredStatus string
}

func (r *restoreUserSubRepoStub) GetByIDIncludeDeleted(_ context.Context, id int64) (*UserSubscription, error) {
	if r.sub == nil || r.sub.ID != id {
		return nil, ErrSubscriptionNotFound
	}
	cp := *r.sub
	return &cp, nil
}

func (r *restoreUserSubRepoStub) ExistsActiveByUserIDAndGroupID(context.Context, int64, int64) (bool, error) {
	return r.existsActive, nil
}

func (r *restoreUserSubRepoStub) Restore(_ context.Context, id int64, restoredStatus string) (*UserSubscription, error) {
	if r.sub == nil || r.sub.ID != id {
		return nil, ErrSubscriptionNotFound
	}
	r.restoreCalls++
	r.restoredStatus = restoredStatus
	cp := *r.sub
	cp.Status = restoredStatus
	cp.DeletedAt = nil
	r.sub = &cp
	return &cp, nil
}

func TestRestoreSubscription_ExpiredActiveRestoresAsExpired(t *testing.T) {
	deletedAt := time.Now().Add(-time.Hour)
	repo := &restoreUserSubRepoStub{
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(-time.Minute),
			DeletedAt: &deletedAt,
		},
	}
	svc := NewSubscriptionService(groupRepoNoop{}, repo, nil, nil, nil)
	t.Cleanup(svc.Stop)

	restored, err := svc.RestoreSubscription(context.Background(), 1)
	require.NoError(t, err)
	require.Equal(t, 1, repo.restoreCalls)
	require.Equal(t, SubscriptionStatusExpired, repo.restoredStatus)
	require.Equal(t, SubscriptionStatusExpired, restored.Status)
	require.Nil(t, restored.DeletedAt)
}

func TestRestoreSubscription_SuspendedKeepsSuspended(t *testing.T) {
	deletedAt := time.Now().Add(-time.Hour)
	originalExpiry := time.Now().Add(24 * time.Hour)
	repo := &restoreUserSubRepoStub{
		sub: &UserSubscription{
			ID:        2,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusSuspended,
			ExpiresAt: originalExpiry,
			DeletedAt: &deletedAt,
		},
	}
	svc := NewSubscriptionService(groupRepoNoop{}, repo, nil, nil, nil)
	t.Cleanup(svc.Stop)

	restored, err := svc.RestoreSubscription(context.Background(), 2)
	require.NoError(t, err)
	require.Equal(t, 1, repo.restoreCalls)
	require.Equal(t, SubscriptionStatusSuspended, repo.restoredStatus)
	require.Equal(t, SubscriptionStatusSuspended, restored.Status)
	require.Equal(t, originalExpiry, restored.ExpiresAt)
	require.Nil(t, restored.DeletedAt)
}

func TestRestoreSubscription_NotRevokedReturnsConflict(t *testing.T) {
	repo := &restoreUserSubRepoStub{
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	svc := NewSubscriptionService(groupRepoNoop{}, repo, nil, nil, nil)
	t.Cleanup(svc.Stop)

	_, err := svc.RestoreSubscription(context.Background(), 1)
	require.ErrorIs(t, err, ErrSubscriptionNotRevoked)
	require.Zero(t, repo.restoreCalls)
}

func TestRestoreSubscription_LiveSubscriptionConflict(t *testing.T) {
	deletedAt := time.Now().Add(-time.Hour)
	repo := &restoreUserSubRepoStub{
		existsActive: true,
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusExpired,
			ExpiresAt: time.Now().Add(-time.Hour),
			DeletedAt: &deletedAt,
		},
	}
	svc := NewSubscriptionService(groupRepoNoop{}, repo, nil, nil, nil)
	t.Cleanup(svc.Stop)

	_, err := svc.RestoreSubscription(context.Background(), 1)
	require.ErrorIs(t, err, ErrSubscriptionRestoreConflict)
	require.Zero(t, repo.restoreCalls)
}

type blockingInFlightRevokeRepo struct {
	userSubRepoNoop

	mu             sync.Mutex
	sub            *UserSubscription
	deleted        bool
	getActiveCalls atomic.Int32
	blockNextLoad  atomic.Bool
	loadStarted    chan struct{}
	releaseLoad    chan struct{}
}

func (r *blockingInFlightRevokeRepo) GetByID(_ context.Context, id int64) (*UserSubscription, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sub == nil || r.sub.ID != id || r.deleted {
		return nil, ErrSubscriptionNotFound
	}
	cp := *r.sub
	return &cp, nil
}

func (r *blockingInFlightRevokeRepo) Delete(_ context.Context, id int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sub == nil || r.sub.ID != id || r.deleted {
		return ErrSubscriptionNotFound
	}
	r.deleted = true
	return nil
}

func (r *blockingInFlightRevokeRepo) GetActiveByUserIDAndGroupID(_ context.Context, userID, groupID int64) (*UserSubscription, error) {
	r.getActiveCalls.Add(1)
	r.mu.Lock()
	var snap *UserSubscription
	if !r.deleted && r.sub != nil && r.sub.UserID == userID && r.sub.GroupID == groupID {
		cp := *r.sub
		snap = &cp
	}
	r.mu.Unlock()

	if r.blockNextLoad.CompareAndSwap(true, false) {
		close(r.loadStarted)
		<-r.releaseLoad
	}
	if snap == nil {
		return nil, ErrSubscriptionNotFound
	}
	return snap, nil
}

func TestRevokeSubscription_BlocksInFlightL1LoadWriteBack(t *testing.T) {
	repo := &blockingInFlightRevokeRepo{
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		loadStarted: make(chan struct{}),
		releaseLoad: make(chan struct{}),
	}
	repo.blockNextLoad.Store(true)

	svc := NewSubscriptionService(groupRepoNoop{}, repo, nil, nil, &config.Config{
		SubscriptionCache: config.SubscriptionCacheConfig{
			L1Size:       16,
			L1TTLSeconds: 60,
		},
	})
	t.Cleanup(svc.Stop)

	inFlightDone := make(chan error, 1)
	go func() {
		_, err := svc.GetActiveSubscription(context.Background(), 10, 20)
		inFlightDone <- err
	}()

	<-repo.loadStarted
	require.NoError(t, svc.RevokeSubscription(context.Background(), 1))

	// A new lookup arriving after revoke must bypass the stale singleflight and hit DB.
	_, err := svc.GetActiveSubscription(context.Background(), 10, 20)
	require.ErrorIs(t, err, ErrSubscriptionNotFound)

	// Allow the pre-revoke load to finish; generation fencing must block L1 write-back.
	close(repo.releaseLoad)
	require.NoError(t, <-inFlightDone)
	svc.subCacheL1.Wait()

	_, cached := svc.subCacheL1.Get(subCacheKey(10, 20))
	require.False(t, cached, "in-flight pre-revoke load must not repopulate L1 cache after revoke")

	_, err = svc.GetActiveSubscription(context.Background(), 10, 20)
	require.ErrorIs(t, err, ErrSubscriptionNotFound)
}

func TestBillingCacheService_DropsQueuedSubscriptionWriteAfterInvalidation(t *testing.T) {
	cacheStub := &fakeSubInvalidationBillingCache{}
	svc := &BillingCacheService{
		cache:          cacheStub,
		cacheWriteChan: make(chan cacheWriteTask, 8),
	}

	key := subCacheKey(10, 20)
	capturedGen := svc.subCacheGeneration(key)

	// Enqueue an async subscription cache population captured BEFORE invalidation.
	require.True(t, svc.enqueueCacheWrite(cacheWriteTask{
		kind:    cacheWriteSetSubscription,
		userID:  10,
		groupID: 20,
		subscriptionData: &subscriptionCacheData{
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		subCacheGen: capturedGen,
		capturedAt:  time.Now(),
	}))

	// Invalidate BEFORE worker drains the queued task.
	require.NoError(t, svc.InvalidateSubscription(context.Background(), 10, 20))

	// Start a worker to drain the queued task and wait for shutdown.
	svc.cacheWriteWg.Add(1)
	go svc.cacheWriteWorker(svc.cacheWriteChan)
	svc.Stop()

	require.Equal(t, int64(0), cacheStub.setSubCalls.Load(), "queued stale subscription write must be dropped after invalidation")
}

func TestRevokeSubscription_TwoInstancePubSubBlocksPeerDelayedWriteBack(t *testing.T) {
	repo := &blockingInFlightRevokeRepo{
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		loadStarted: make(chan struct{}),
		releaseLoad: make(chan struct{}),
	}
	repo.blockNextLoad.Store(true)

	sharedPubSub := &fakeSubInvalidationBillingCache{}
	billingA := &BillingCacheService{cache: sharedPubSub}
	billingB := &BillingCacheService{
		cache:          sharedPubSub,
		cacheWriteChan: make(chan cacheWriteTask, 8),
	}
	cfg := &config.Config{
		SubscriptionCache: config.SubscriptionCacheConfig{
			L1Size:       16,
			L1TTLSeconds: 60,
		},
	}
	svcA := NewSubscriptionService(groupRepoNoop{}, repo, billingA, nil, cfg)
	t.Cleanup(svcA.Stop)
	svcB := NewSubscriptionService(groupRepoNoop{}, repo, billingB, nil, cfg)
	t.Cleanup(svcB.Stop)

	// Capture instance B's billing cache generation before revoke and queue a stale write.
	preRevokeBillingGen := billingB.subCacheGeneration(subCacheKey(10, 20))
	require.True(t, billingB.enqueueCacheWrite(cacheWriteTask{
		kind:    cacheWriteSetSubscription,
		userID:  10,
		groupID: 20,
		subscriptionData: &subscriptionCacheData{
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		subCacheGen: preRevokeBillingGen,
		capturedAt:  time.Now(),
	}))

	// Instance B starts an in-flight L1 load before instance A revokes.
	inFlightDone := make(chan error, 1)
	go func() {
		_, err := svcB.GetActiveSubscription(context.Background(), 10, 20)
		inFlightDone <- err
	}()

	<-repo.loadStarted
	require.NoError(t, svcA.RevokeSubscription(context.Background(), 1))

	// Release instance B's delayed load and drain its queued async billing write.
	close(repo.releaseLoad)
	require.NoError(t, <-inFlightDone)
	svcB.subCacheL1.Wait()

	billingB.cacheWriteWg.Add(1)
	go billingB.cacheWriteWorker(billingB.cacheWriteChan)
	billingB.Stop()

	_, cachedOnB := svcB.subCacheL1.Get(subCacheKey(10, 20))
	require.False(t, cachedOnB, "peer instance B must block stale L1 write-back after Pub/Sub invalidation")
	require.Equal(t, int64(0), sharedPubSub.setSubCalls.Load(), "peer instance B must drop queued async Redis write after Pub/Sub invalidation")

	_, err := svcB.GetActiveSubscription(context.Background(), 10, 20)
	require.ErrorIs(t, err, ErrSubscriptionNotFound)
}

type concurrentRestoreRepoStub struct {
	userSubRepoNoop

	mu             sync.Mutex
	sub            *UserSubscription
	restoreSuccess atomic.Int32
	bothRead       sync.WaitGroup
}

func (r *concurrentRestoreRepoStub) GetByIDIncludeDeleted(_ context.Context, id int64) (*UserSubscription, error) {
	r.mu.Lock()
	if r.sub == nil || r.sub.ID != id {
		r.mu.Unlock()
		return nil, ErrSubscriptionNotFound
	}
	cp := *r.sub
	r.mu.Unlock()
	r.bothRead.Done()
	r.bothRead.Wait()
	return &cp, nil
}

func (r *concurrentRestoreRepoStub) ExistsActiveByUserIDAndGroupID(context.Context, int64, int64) (bool, error) {
	return false, nil
}

func (r *concurrentRestoreRepoStub) Restore(_ context.Context, id int64, restoredStatus string) (*UserSubscription, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sub == nil || r.sub.ID != id {
		return nil, ErrSubscriptionNotFound
	}
	// Mirrors conditional SQL WHERE id = $1 AND deleted_at IS NOT NULL.
	if r.sub.DeletedAt == nil {
		return nil, ErrSubscriptionNotRevoked
	}
	r.restoreSuccess.Add(1)
	cp := *r.sub
	cp.Status = restoredStatus
	cp.DeletedAt = nil
	r.sub = &cp
	return &cp, nil
}

func TestRestoreSubscription_ConcurrentRestoresAllowOnlyOneSuccess(t *testing.T) {
	deletedAt := time.Now().Add(-time.Hour)
	repo := &concurrentRestoreRepoStub{
		sub: &UserSubscription{
			ID:        77,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(24 * time.Hour),
			DeletedAt: &deletedAt,
		},
	}
	repo.bothRead.Add(2)

	svc := NewSubscriptionService(groupRepoNoop{}, repo, nil, nil, nil)
	t.Cleanup(svc.Stop)

	errs := make([]error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	for i := range 2 {
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = svc.RestoreSubscription(context.Background(), 77)
		}(i)
	}
	wg.Wait()

	var okCount, notRevokedCount int
	for _, err := range errs {
		if err == nil {
			okCount++
		} else if errors.Is(err, ErrSubscriptionNotRevoked) {
			notRevokedCount++
		} else {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	require.Equal(t, 1, okCount, "exactly one concurrent restore must succeed")
	require.Equal(t, 1, notRevokedCount, "losing concurrent restore must fail with ErrSubscriptionNotRevoked")
	require.Equal(t, int32(1), repo.restoreSuccess.Load())
}

type epochFencingBillingCacheStub struct {
	fakeSubInvalidationBillingCache

	epochErr            error
	epochVal            int64
	setSubIfEpochCalls  atomic.Int64
	updateSubUsageCalls atomic.Int64
}

func (f *epochFencingBillingCacheStub) GetSubscriptionCacheEpoch(context.Context, int64, int64) (int64, error) {
	if f.epochErr != nil {
		return 0, f.epochErr
	}
	return f.epochVal, nil
}

func (f *epochFencingBillingCacheStub) SetSubscriptionCacheIfEpoch(context.Context, int64, int64, *SubscriptionCacheData, int64) error {
	f.setSubIfEpochCalls.Add(1)
	return nil
}

func (f *epochFencingBillingCacheStub) UpdateSubscriptionUsage(context.Context, int64, int64, float64) error {
	f.updateSubUsageCalls.Add(1)
	return nil
}

func TestBillingCacheService_EpochLookupErrorFailsClosedSkipsCacheWrite(t *testing.T) {
	cacheStub := &epochFencingBillingCacheStub{
		epochErr: errors.New("redis epoch read timeout"),
	}
	repo := &revokeCacheUserSubRepoStub{
		sub: &UserSubscription{
			ID:        1,
			UserID:    10,
			GroupID:   20,
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
	}
	svc := &BillingCacheService{
		cache:          cacheStub,
		subRepo:        repo,
		cacheWriteChan: make(chan cacheWriteTask, 8),
	}

	got, err := svc.GetSubscriptionStatus(context.Background(), 10, 20)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, SubscriptionStatusActive, got.Status)

	// Also verify worker fail-closed guard if an un-fenced task reaches an epoch-capable cache.
	require.True(t, svc.enqueueCacheWrite(cacheWriteTask{
		kind:    cacheWriteSetSubscription,
		userID:  10,
		groupID: 20,
		subscriptionData: &subscriptionCacheData{
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		subCacheGen:   svc.subCacheGeneration(subCacheKey(10, 20)),
		hasRedisEpoch: false,
		capturedAt:    time.Now(),
	}))

	svc.cacheWriteWg.Add(1)
	go svc.cacheWriteWorker(svc.cacheWriteChan)
	svc.Stop()

	require.Equal(t, int64(0), cacheStub.setSubCalls.Load(), "must never fall back to un-fenced SetSubscriptionCache on epoch error")
	require.Equal(t, int64(0), cacheStub.setSubIfEpochCalls.Load(), "must skip cache write when epoch lookup failed")
}

func TestBillingCacheService_DropsStaleAgedSubscriptionWriteTask(t *testing.T) {
	cacheStub := &epochFencingBillingCacheStub{epochVal: 0}
	svc := &BillingCacheService{
		cache:          cacheStub,
		cacheWriteChan: make(chan cacheWriteTask, 8),
	}

	key := subCacheKey(10, 20)
	gen := svc.subCacheGeneration(key)
	expiredCapture := time.Now().Add(-maxSubscriptionCacheWriteAge - time.Second)

	// Stale-aged set and usage update tasks must be dropped even without invalidation.
	require.True(t, svc.enqueueCacheWrite(cacheWriteTask{
		kind:    cacheWriteSetSubscription,
		userID:  10,
		groupID: 20,
		subscriptionData: &subscriptionCacheData{
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		subCacheGen:   gen,
		redisEpoch:    0,
		hasRedisEpoch: true,
		capturedAt:    expiredCapture,
	}))
	require.True(t, svc.enqueueCacheWrite(cacheWriteTask{
		kind:        cacheWriteUpdateSubscriptionUsage,
		userID:      10,
		groupID:     20,
		amount:      1.25,
		subCacheGen: gen,
		capturedAt:  expiredCapture,
	}))

	svc.cacheWriteWg.Add(1)
	go svc.cacheWriteWorker(svc.cacheWriteChan)
	svc.Stop()

	require.Equal(t, int64(0), cacheStub.setSubCalls.Load())
	require.Equal(t, int64(0), cacheStub.setSubIfEpochCalls.Load(), "delayed subscription write older than maxSubscriptionCacheWriteAge must be dropped")
	require.Equal(t, int64(0), cacheStub.updateSubUsageCalls.Load(), "delayed subscription usage update older than maxSubscriptionCacheWriteAge must be dropped")

	// Control check: fresh task with matching epoch succeeds.
	svc2 := &BillingCacheService{
		cache:          cacheStub,
		cacheWriteChan: make(chan cacheWriteTask, 8),
	}
	require.True(t, svc2.enqueueCacheWrite(cacheWriteTask{
		kind:    cacheWriteSetSubscription,
		userID:  10,
		groupID: 20,
		subscriptionData: &subscriptionCacheData{
			Status:    SubscriptionStatusActive,
			ExpiresAt: time.Now().Add(time.Hour),
		},
		subCacheGen:   svc2.subCacheGeneration(key),
		redisEpoch:    0,
		hasRedisEpoch: true,
		capturedAt:    time.Now(),
	}))
	svc2.cacheWriteWg.Add(1)
	go svc2.cacheWriteWorker(svc2.cacheWriteChan)
	svc2.Stop()

	require.Equal(t, int64(1), cacheStub.setSubIfEpochCalls.Load(), "fresh task within maxSubscriptionCacheWriteAge must succeed")
	require.Equal(t, int64(0), cacheStub.setSubCalls.Load())
}
