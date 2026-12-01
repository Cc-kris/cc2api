package repository

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/testutil/billingredisfixture"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

var inflightFixtureScripts = []*redis.Script{
	reserveInflightBalanceScript, renewInflightBalanceScript, releaseInflightBalanceScript, deductBalanceScript,
}

func newInflightTestEnv(t *testing.T, enabled bool, ttlSeconds int) (*miniredis.Miniredis, *billingCache, *service.BillingCacheService) {
	t.Helper()
	fixture, rdb := billingredisfixture.New(t, billingredisfixture.Options{Scripts: inflightFixtureScripts})
	cache := &billingCache{rdb: rdb}
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{
		Enabled:          enabled,
		TTLSeconds:       ttlSeconds,
		DefaultMaxTokens: 8192,
	}
	svc := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)
	return fixture.Keyspace(), cache, svc
}

func inflightCount(t *testing.T, cache *billingCache, userID int64) int64 {
	t.Helper()
	zkey, _ := billingInflightKeys(userID)
	n, err := cache.rdb.ZCard(context.Background(), zkey).Result()
	require.NoError(t, err)
	return n
}

func TestInflightReservation_ConcurrentAdmitsOnlyWhatBalanceCovers(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 42}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	const n = 20
	var admitted, rejected atomic.Int32
	releases := make(chan func(), n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.3)
			if err != nil {
				if !errors.Is(err, service.ErrInsufficientBalance) {
					t.Errorf("unexpected error: %v", err)
				}
				rejected.Add(1)
				return
			}
			admitted.Add(1)
			releases <- release
		}()
	}
	close(start)
	wg.Wait()
	close(releases)

	// balance 1.0, estimate 0.3: first always admitted, then while 1.0 - inflight >= 0.3 → 3 total.
	require.Equal(t, int32(3), admitted.Load())
	require.Equal(t, int32(n-3), rejected.Load())
	require.Equal(t, int64(3), inflightCount(t, cache, user.ID))

	for release := range releases {
		release()
		release() // idempotent
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))

	// After release, capacity is available again.
	release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.3)
	require.NoError(t, err)
	release()
}

func TestInflightReservation_FirstRequestAlwaysAdmitted(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 7}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.01))

	release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 5)
	require.NoError(t, err, "a lone request keeps legacy behavior even if estimate exceeds balance")
	_, err = svc.ReserveInflightBalance(ctx, user, nil, nil, 0.001)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	release()
	release2, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.001)
	require.NoError(t, err)
	release2()
}

func TestInflightReservation_TTLExpiryFreesLeakedReservation(t *testing.T) {
	data, cache, svc := newInflightTestEnv(t, true, 1)
	ctx := context.Background()
	user := &service.User{ID: 9}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	_, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.8) // leaked: never released
	require.NoError(t, err)
	_, err = svc.ReserveInflightBalance(ctx, user, nil, nil, 0.8)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)

	zkey, hkey := billingInflightKeys(user.ID)
	require.Equal(t, time.Second, data.TTL(zkey))
	require.Equal(t, time.Second, data.TTL(hkey))
	data.FastForward(time.Second)
	require.False(t, data.Exists(zkey))
	require.False(t, data.Exists(hkey))
	release, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0.8)
	require.NoError(t, err)
	require.Equal(t, int64(1), inflightCount(t, cache, user.ID))
	release()
}

func TestInflightReservation_DisabledKeepsLegacyBehavior(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, false, 60)
	ctx := context.Background()
	user := &service.User{ID: 11}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.01))
	require.False(t, svc.InflightReservationEnabled())
	for i := 0; i < 5; i++ {
		_, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 10)
		require.NoError(t, err)
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_SubscriptionUnaffected(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 12}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0))
	group := &service.Group{ID: 1, SubscriptionType: service.SubscriptionTypeSubscription}
	sub := &service.UserSubscription{ID: 1}
	for i := 0; i < 5; i++ {
		_, err := svc.ReserveInflightBalance(ctx, user, group, sub, 10)
		require.NoError(t, err)
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_ZeroEstimateSkips(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 13}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1))
	_, err := svc.ReserveInflightBalance(ctx, user, nil, nil, 0)
	require.NoError(t, err)
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

// downReserveCache 余额读取正常，但预留走一个已关闭的 Redis。
type downReserveCache struct {
	service.BillingCache
	down *billingCache
}

func (d *downReserveCache) ReserveInflightBalance(ctx context.Context, userID int64, requestID string, amount, balance float64, ttl time.Duration) (bool, float64, error) {
	return d.down.ReserveInflightBalance(ctx, userID, requestID, amount, balance, ttl)
}

func (d *downReserveCache) ReleaseInflightBalance(ctx context.Context, userID int64, requestID string) error {
	return d.down.ReleaseInflightBalance(ctx, userID, requestID)
}

func TestInflightReservation_RedisDownFailsOpen(t *testing.T) {
	_, rdb := billingredisfixture.New(t, billingredisfixture.Options{})
	up := &billingCache{rdb: rdb}
	require.NoError(t, up.SetUserBalance(context.Background(), 5, 0.01))

	down, downRDB := billingredisfixture.New(t, billingredisfixture.Options{Unavailable: true})

	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	svc := service.NewBillingCacheService(&downReserveCache{BillingCache: up, down: &billingCache{rdb: downRDB}}, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)

	user := &service.User{ID: 5}
	for i := 0; i < 3; i++ {
		release, err := svc.ReserveInflightBalance(context.Background(), user, nil, nil, 100)
		require.NoError(t, err)
		release()
	}
	require.Equal(t, 3, down.FailedAttempts(), "fail-open must follow an attempted Redis operation each time")
}

func TestInflightReservation_ScriptErrorSurfaces(t *testing.T) {
	fixture, rdb := billingredisfixture.New(t, billingredisfixture.Options{Scripts: inflightFixtureScripts, AllowWrongType: true})
	data, cache := fixture.Keyspace(), &billingCache{rdb: rdb}
	zkey, hkey := billingInflightKeys(1)
	require.NoError(t, data.Set(zkey, "not a sorted set"))
	allowed, _, err := cache.ReserveInflightBalance(context.Background(), 1, "r", 1, 1, time.Second)
	require.ErrorIs(t, err, miniredis.ErrWrongType)
	require.False(t, allowed)
	require.False(t, data.Exists(hkey), "a script error before admission must not write a reservation")
}

// 回归：原实现在 handler 返回时即释放预留，而计费（RecordUsage → 余额缓存扣减）是异步的，
// 窗口内的顺序请求看到「在途=0 且余额未扣」全部放行（余额 $1、5×$0.9 → -4.40）。
// 现在预留由计费任务在余额缓存扣减之后才释放。
func TestInflightReservation_SequentialInBillingWindowAdmitsOnlyWhatBalanceCovers(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 77}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	const cost = 0.9
	var pendingBilling []func()
	admitted := 0
	for i := 0; i < 5; i++ {
		res, err := svc.ReserveInflight(ctx, user, nil, nil, cost)
		if err != nil {
			require.ErrorIs(t, err, service.ErrInsufficientBalance)
			continue
		}
		admitted++
		taskDone := res.Acquire() // handler submits the async billing task
		res.HandlerDone()         // handler returns before billing lands
		pendingBilling = append(pendingBilling, func() {
			require.NoError(t, cache.DeductUserBalance(ctx, user.ID, cost))
			taskDone()
		})
	}
	require.Equal(t, 1, admitted, "requests arriving before billing lands must not be admitted")

	for _, bill := range pendingBilling {
		bill()
	}
	bal, err := cache.GetUserBalance(ctx, user.ID)
	require.NoError(t, err)
	require.InDelta(t, 0.1, bal, 1e-9)
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_RenewalKeepsStreamingReservationAlive(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 1)
	ctx := context.Background()
	user := &service.User{ID: 78}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 1.0))

	res, err := svc.ReserveInflight(ctx, user, nil, nil, 0.8)
	require.NoError(t, err)
	require.NotNil(t, res)
	t.Cleanup(res.HandlerDone)
	time.Sleep(2500 * time.Millisecond) // streaming well past the 1s TTL
	_, err = svc.ReserveInflight(ctx, user, nil, nil, 0.8)
	require.ErrorIs(t, err, service.ErrInsufficientBalance, "renewed reservation must still count")
	require.Equal(t, int64(1), inflightCount(t, cache, user.ID))

	res.HandlerDone()
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))

	ok, err := cache.RenewInflightBalance(ctx, user.ID, "missing", time.Second)
	require.NoError(t, err)
	require.False(t, ok, "renew must not resurrect a released reservation")
}

func TestInflightReservation_RenewExtendsOnlyShorterKeyTTL(t *testing.T) {
	data, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	const userID = 84
	zkey, hkey := billingInflightKeys(userID)
	allowed, _, err := cache.ReserveInflightBalance(ctx, userID, "live", 0.5, 1, time.Minute)
	require.NoError(t, err)
	require.True(t, allowed)

	for _, keys := range [][2]string{{zkey, hkey}, {hkey, zkey}} {
		data.SetTTL(keys[0], time.Second)
		data.SetTTL(keys[1], 2*time.Minute)
		ok, err := cache.RenewInflightBalance(ctx, userID, "live", time.Minute)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, time.Minute, data.TTL(keys[0]))
		require.Equal(t, 2*time.Minute, data.TTL(keys[1]))
	}
}

func TestInflightReservation_RenewDoesNotResurrectExpiredMember(t *testing.T) {
	data, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	userID := int64(79)
	zkey, hkey := billingInflightKeys(userID)
	// 已过期但尚未被惰性清理的成员（score 在过去）。
	added, err := data.ZAdd(zkey, float64(time.Now().UnixMilli()-1000), "stale")
	require.NoError(t, err)
	require.True(t, added)
	data.HSet(hkey, "stale", "0.5")

	ok, err := cache.RenewInflightBalance(ctx, userID, "stale", time.Minute)
	require.NoError(t, err)
	require.False(t, ok, "renew must not resurrect an expired member")
	require.Equal(t, int64(0), inflightCount(t, cache, userID))
	require.False(t, data.Exists(hkey))
}

func TestInflightReservation_ReservePrunesExpiredMembersWithoutDroppingLiveHold(t *testing.T) {
	data, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	userID := int64(83)
	zkey, hkey := billingInflightKeys(userID)
	now := time.Now()
	for _, member := range []string{"stale1", "stale2"} {
		added, err := data.ZAdd(zkey, float64(now.Add(-time.Minute).UnixMilli()), member)
		require.NoError(t, err)
		require.True(t, added)
		data.HSet(hkey, member, "0.5")
	}
	added, err := data.ZAdd(zkey, float64(now.Add(time.Minute).UnixMilli()), "live")
	require.NoError(t, err)
	require.True(t, added)
	data.HSet(hkey, "live", "0.4")

	allowed, sum, err := cache.ReserveInflightBalanceCovered(ctx, userID, "new", 0.5, 1, time.Minute)
	require.NoError(t, err)
	require.True(t, allowed)
	require.InDelta(t, 0.4, sum, 1e-9)
	require.Equal(t, int64(2), inflightCount(t, cache, userID))
	fields, err := data.HKeys(hkey)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"live", "new"}, fields)
}

// ---------------------------------------------------------------------------
// CCAI 本地：确定金额费用（ReserveFixedCharge，x_search / Seedance 视频）
// ---------------------------------------------------------------------------

// AC38：x_search 单价 0.025，余额 0.03。即使没有在途请求也要求余额覆盖金额；
// 第二个并发请求因 0.03 − 0.025 < 0.025 被拒。
func TestInflightReservation_FixedChargeRequiresCover(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 80}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.03))

	first, err := svc.ReserveFixedCharge(ctx, user, nil, nil, 0.025)
	require.NoError(t, err)
	require.NotNil(t, first)
	_, err = svc.ReserveFixedCharge(ctx, user, nil, nil, 0.025)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	first.HandlerDone()
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))

	// 没有在途请求时，金额超过余额也拒绝（与 ReserveInflight 的「首个请求总是放行」不同）。
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.02))
	_, err = svc.ReserveFixedCharge(ctx, user, nil, nil, 0.025)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_FixedChargeConcurrentAtomic(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 81}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.03))

	const n = 10
	var admitted, rejected atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	holds := make(chan *service.InflightReservation, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := svc.ReserveFixedCharge(ctx, user, nil, nil, 0.025)
			if err != nil {
				if !errors.Is(err, service.ErrInsufficientBalance) {
					t.Errorf("unexpected error: %v", err)
				}
				rejected.Add(1)
				return
			}
			admitted.Add(1)
			holds <- res
		}()
	}
	close(start)
	wg.Wait()
	close(holds)
	require.Equal(t, int32(1), admitted.Load())
	require.Equal(t, int32(n-1), rejected.Load())
	for res := range holds {
		res.HandlerDone()
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestInflightReservation_FixedChargeDisabledOrSubscriptionSkips(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, false, 60)
	ctx := context.Background()
	user := &service.User{ID: 82}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.01))
	res, err := svc.ReserveFixedCharge(ctx, user, nil, nil, 1)
	require.NoError(t, err, "disabled: admission is decided by CheckBillingEligibility only")
	require.Nil(t, res)

	_, cache2, svc2 := newInflightTestEnv(t, true, 60)
	require.NoError(t, cache2.SetUserBalance(ctx, user.ID, 0))
	group := &service.Group{ID: 2, SubscriptionType: service.SubscriptionTypeSubscription}
	res, err = svc2.ReserveFixedCharge(ctx, user, group, &service.UserSubscription{ID: 2}, 1)
	require.NoError(t, err)
	require.Nil(t, res)
	require.Equal(t, int64(0), inflightCount(t, cache2, user.ID))
}
