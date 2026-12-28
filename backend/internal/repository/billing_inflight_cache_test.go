package repository

import (
	"context"
	"errors"
	"strconv"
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
	reserveInflightBalanceScript,
	renewInflightBalanceScript,
	releaseInflightBalanceScript,
	reserveInflightScopeScript,
	renewInflightScopeScript,
	releaseInflightScopeScript,
	deductBalanceScript,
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

	first, err := svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 0.025)
	require.NoError(t, err)
	require.NotNil(t, first)
	_, err = svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 0.025)
	require.ErrorIs(t, err, service.ErrInsufficientBalance)
	first.HandlerDone()
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))

	// 没有在途请求时，金额超过余额也拒绝（与 ReserveInflight 的「首个请求总是放行」不同）。
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.02))
	_, err = svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 0.025)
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
			res, err := svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 0.025)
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

func TestInflightReservation_FixedChargeDisabledStillChecksAffordabilityAndSubscriptionNoLimitSkips(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, false, 60)
	ctx := context.Background()
	user := &service.User{ID: 82}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 0.01))
	res, err := svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 1)
	require.ErrorIs(t, err, service.ErrInsufficientBalance, "V11-R07: 确定金额费用即使关闭在途预占也要校验余额覆盖")
	require.Nil(t, res)

	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 2.0))
	res, err = svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 1)
	require.NoError(t, err)
	require.Nil(t, res, "关闭在途预占且余额充足时不登记 Redis 预留")

	_, cache2, svc2 := newInflightTestEnv(t, true, 60)
	require.NoError(t, cache2.SetUserBalance(ctx, user.ID, 0))
	group := &service.Group{ID: 2, SubscriptionType: service.SubscriptionTypeSubscription}
	res, err = svc2.ReserveFixedCharge(ctx, user, nil, group, &service.UserSubscription{ID: 2}, 1)
	require.NoError(t, err)
	require.Nil(t, res)
	require.Equal(t, int64(0), inflightCount(t, cache2, user.ID))
}

func TestInflightScopeReservation_ReturnsOthersAndReleases(t *testing.T) {
	mr, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := context.Background()

	others, err := cache.ReserveInflightScope(ctx, "apikey:7", "r1", 3, time.Minute)
	require.NoError(t, err)
	require.Zero(t, others)
	others, err = cache.ReserveInflightScope(ctx, "apikey:7", "r2", 2, time.Minute)
	require.NoError(t, err)
	require.InDelta(t, 3, others, 1e-9, "返回登记前其他在途预留的合计")
	others, err = cache.ReserveInflightScope(ctx, "sub:7", "r3", 5, time.Minute)
	require.NoError(t, err)
	require.Zero(t, others, "不同维度互不影响")

	require.NoError(t, cache.ReleaseInflightScope(ctx, "apikey:7", "r1"))
	require.NoError(t, cache.ReleaseInflightScope(ctx, "apikey:7", "r1"))
	others, err = cache.ReserveInflightScope(ctx, "apikey:7", "r4", 1, time.Minute)
	require.NoError(t, err)
	require.InDelta(t, 2, others, 1e-9)

	mr.FastForward(2 * time.Minute)
	others, err = cache.ReserveInflightScope(ctx, "apikey:7", "r5", 1, time.Minute)
	require.NoError(t, err)
	require.Zero(t, others, "过期预留不再计入")
}

func TestReserveFixedCharge_ConcurrentChargesAdmitOnlyWhatAPIKeyQuotaCovers(t *testing.T) {
	_, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 42}
	apiKey := &service.APIKey{ID: 9, UserID: user.ID, Quota: 1.0}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 100))

	const n = 20
	var admitted atomic.Int32
	reservations := make(chan *service.InflightReservation, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := svc.ReserveFixedCharge(ctx, user, apiKey, nil, nil, 0.3)
			if err != nil {
				if !errors.Is(err, service.ErrAPIKeyQuotaExhausted) {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			admitted.Add(1)
			reservations <- res
		}()
	}
	close(start)
	wg.Wait()
	close(reservations)

	require.Equal(t, int32(3), admitted.Load(), "Key 额度 1.0、每笔 0.3：同时在途的不超过 3 笔")
	for res := range reservations {
		res.Release()
	}
	zkey, _ := billingInflightScopeKeys("apikey:9")
	remaining, err := cache.rdb.ZCard(ctx, zkey).Result()
	require.NoError(t, err)
	require.Zero(t, remaining)
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

func TestReserveFixedCharge_ConcurrentChargesAdmitOnlyWhatSubscriptionLimitCovers(t *testing.T) {
	mr, cache, svc := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 43}
	daily := 1.0
	group := &service.Group{ID: 55, SubscriptionType: service.SubscriptionTypeSubscription, DailyLimitUSD: &daily}
	sub := &service.UserSubscription{ID: 77, UserID: user.ID, GroupID: group.ID}
	mr.HSet(billingSubKey(user.ID, group.ID),
		subFieldStatus, service.SubscriptionStatusActive,
		subFieldExpiresAt, strconv.FormatInt(time.Now().Add(24*time.Hour).Unix(), 10),
		subFieldDailyUsage, "0.1",
	)

	const n = 15
	var admitted atomic.Int32
	reservations := make(chan *service.InflightReservation, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := svc.ReserveFixedCharge(ctx, user, nil, group, sub, 0.3)
			if err != nil {
				if !errors.Is(err, service.ErrDailyLimitExceeded) {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			admitted.Add(1)
			reservations <- res
		}()
	}
	close(start)
	wg.Wait()
	close(reservations)

	require.Equal(t, int32(3), admitted.Load(), "订阅日剩余 0.9、每笔 0.3：同时在途不超过 3 笔")
	for res := range reservations {
		res.Release()
	}
	zkey, _ := billingInflightScopeKeys("sub:77")
	remaining, err := cache.rdb.ZCard(ctx, zkey).Result()
	require.NoError(t, err)
	require.Zero(t, remaining)
}

type inflightFailCloseUserRepo struct {
	service.UserRepository
	balance float64
	err     error
}

func (r *inflightFailCloseUserRepo) GetByID(_ context.Context, id int64) (*service.User, error) {
	if r.err != nil {
		return nil, r.err
	}
	return &service.User{ID: id, Balance: r.balance}, nil
}

type failingScopeBillingCache struct {
	*billingCache
	balanceReserveErr         error
	balanceWriteThenReturnErr error
	scopeErr                  error
	scopeWriteThenReturnErr   error
}

func (c *failingScopeBillingCache) ReserveInflightBalancePending(ctx context.Context, userID int64, requestID string, amount float64, ttl time.Duration) (float64, error) {
	if c.balanceWriteThenReturnErr != nil {
		// 模拟 Redis 已成功写入预留但客户端收到超时/网络错误（写结果不确定）
		_, _ = c.billingCache.ReserveInflightBalancePending(ctx, userID, requestID, amount, ttl)
		return 0, c.balanceWriteThenReturnErr
	}
	if c.balanceReserveErr != nil {
		return 0, c.balanceReserveErr
	}
	return c.billingCache.ReserveInflightBalancePending(ctx, userID, requestID, amount, ttl)
}

func (c *failingScopeBillingCache) ReserveInflightBalanceCovered(ctx context.Context, userID int64, requestID string, amount, balance float64, ttl time.Duration) (bool, float64, error) {
	if c.balanceReserveErr != nil {
		return false, 0, c.balanceReserveErr
	}
	return c.billingCache.ReserveInflightBalanceCovered(ctx, userID, requestID, amount, balance, ttl)
}

func (c *failingScopeBillingCache) ReserveInflightScope(ctx context.Context, scope, requestID string, amount float64, ttl time.Duration) (float64, error) {
	if c.scopeWriteThenReturnErr != nil {
		_, _ = c.billingCache.ReserveInflightScope(ctx, scope, requestID, amount, ttl)
		return 0, c.scopeWriteThenReturnErr
	}
	if c.scopeErr != nil {
		return 0, c.scopeErr
	}
	return c.billingCache.ReserveInflightScope(ctx, scope, requestID, amount, ttl)
}

type bareBillingCacheNoInflight struct {
	service.BillingCache
	balance float64
}

func (c *bareBillingCacheNoInflight) GetUserBalance(context.Context, int64) (float64, error) {
	return c.balance, nil
}

// P0-02: Redis 写入已落地但返回超时/错误（写结果不确定）时，必须对当前失败维度与先前已登记维度全部执行补偿释放，不留悬空预留。
func TestReserveFixedCharge_CompensatesReleaseWhenRedisWriteSucceededBeforeError(t *testing.T) {
	ctx := context.Background()

	t.Run("balance write succeeded then returned error compensates release", func(t *testing.T) {
		_, baseCache, _ := newInflightTestEnv(t, true, 60)
		cache := &failingScopeBillingCache{
			billingCache:              baseCache,
			balanceWriteThenReturnErr: errors.New("i/o timeout after redis write"),
		}
		cfg := &config.Config{}
		cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
		svc := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(svc.Stop)

		require.NoError(t, baseCache.SetUserBalance(ctx, 95, 100))
		res, err := svc.ReserveFixedCharge(ctx, &service.User{ID: 95}, nil, nil, nil, 5.0)
		require.ErrorIs(t, err, service.ErrBillingServiceUnavailable)
		require.Nil(t, res)
		require.Equal(t, int64(0), inflightCount(t, baseCache, 95), "余额维度不确定失败时必须补偿释放已写入的预留")
	})

	t.Run("scope write succeeded then returned error compensates both scope and balance", func(t *testing.T) {
		_, baseCache, _ := newInflightTestEnv(t, true, 60)
		cache := &failingScopeBillingCache{
			billingCache:            baseCache,
			scopeWriteThenReturnErr: errors.New("i/o timeout after scope write"),
		}
		cfg := &config.Config{}
		cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
		svc := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(svc.Stop)

		user := &service.User{ID: 96}
		apiKey := &service.APIKey{ID: 39, UserID: user.ID, Quota: 100}
		require.NoError(t, baseCache.SetUserBalance(ctx, user.ID, 100))

		res, err := svc.ReserveFixedCharge(ctx, user, apiKey, nil, nil, 5.0)
		require.ErrorIs(t, err, service.ErrBillingServiceUnavailable)
		require.Nil(t, res)
		require.Equal(t, int64(0), inflightCount(t, baseCache, user.ID), "余额维度必须已回滚")
		scopeZKey, _ := billingInflightScopeKeys("apikey:39")
		scopeRemaining, err := baseCache.rdb.ZCard(ctx, scopeZKey).Result()
		require.NoError(t, err)
		require.Zero(t, scopeRemaining, "当前失败的 scope 维度也必须补偿释放，不得留下悬空预留")
	})
}

// P0-02: 显式启用在途预留但缓存缺失所需接口时，ReserveFixedCharge 必须 fail-close，普通 V03 ReserveInflight 保持 fail-open。
func TestReserveFixedCharge_MissingRequiredInterfaceFailsClosed(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	svc := service.NewBillingCacheService(&bareBillingCacheNoInflight{balance: 100}, nil, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)

	user := &service.User{ID: 97}
	res, err := svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 1.0)
	require.ErrorIs(t, err, service.ErrBillingServiceUnavailable, "确定金额 ReserveFixedCharge 缺失预留接口时必须 fail-close")
	require.Nil(t, res)

	// 普通 V03 ReserveInflight 保持原有 fail-open 行为
	estRes, estErr := svc.ReserveInflight(ctx, user, nil, nil, 1.0)
	require.NoError(t, estErr)
	require.Nil(t, estRes)
}

// P0-01: 余额维度采用“先原子登记本次预留获取 pendingBefore，再读权威余额比较 pendingBefore + amount <= balance”：
// 即使缓存快照是旧的 100 美元、同时权威余额已被并发扣减至 0.4 美元，仍按权威余额精确拒绝，彻底消除旧余额穿透窗口。
func TestReserveFixedCharge_BalancePendingRegisteredBeforeAuthoritativeRead(t *testing.T) {
	_, cache, _ := newInflightTestEnv(t, true, 60)
	ctx := context.Background()
	user := &service.User{ID: 98}
	// 故意在 Redis 缓存里放陈旧的高余额 100，而权威 DB 余额只剩 1.0
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 100))
	authoritativeRepo := &inflightFailCloseUserRepo{balance: 1.0}
	cfg := &config.Config{}
	cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
	svc := service.NewBillingCacheService(cache, authoritativeRepo, nil, nil, nil, nil, cfg, nil)
	t.Cleanup(svc.Stop)

	const n = 12
	var admitted atomic.Int32
	holds := make(chan *service.InflightReservation, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			res, err := svc.ReserveFixedCharge(ctx, user, nil, nil, nil, 0.3)
			if err != nil {
				if !errors.Is(err, service.ErrInsufficientBalance) {
					t.Errorf("unexpected error: %v", err)
				}
				return
			}
			admitted.Add(1)
			holds <- res
		}()
	}
	close(start)
	wg.Wait()
	close(holds)

	require.Equal(t, int32(3), admitted.Load(), "权威余额 1.0、每笔 0.3：即使缓存是陈旧的 100，也只放行 3 笔")
	for res := range holds {
		res.HandlerDone()
	}
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
}

// P0-02: 确定金额 ReserveFixedCharge 在 Redis 故障（余额预留或 scope 预留失败）或余额读取失败时必须 fail-close 返回错误并回滚已登记预留。
func TestReserveFixedCharge_FailClosedOnRedisErrorAndRollsBack(t *testing.T) {
	ctx := context.Background()
	t.Run("redis unavailable fails closed on balance dimension", func(t *testing.T) {
		_, baseCache, _ := newInflightTestEnv(t, true, 60)
		cache := &failingScopeBillingCache{billingCache: baseCache, balanceReserveErr: errors.New("redis balance reserve down")}
		cfg := &config.Config{}
		cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
		svc := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(svc.Stop)

		require.NoError(t, baseCache.SetUserBalance(ctx, 91, 100))
		res, err := svc.ReserveFixedCharge(ctx, &service.User{ID: 91}, nil, nil, nil, 1.0)
		require.ErrorIs(t, err, service.ErrBillingServiceUnavailable)
		require.Nil(t, res)
	})

	t.Run("balance read error fails closed", func(t *testing.T) {
		_, cache, _ := newInflightTestEnv(t, true, 60)
		cfg := &config.Config{}
		cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
		svc := service.NewBillingCacheService(cache, &inflightFailCloseUserRepo{err: errors.New("db down")}, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(svc.Stop)

		res, err := svc.ReserveFixedCharge(ctx, &service.User{ID: 94}, nil, nil, nil, 1.0)
		require.ErrorIs(t, err, service.ErrBillingServiceUnavailable)
		require.Nil(t, res)
	})

	t.Run("scope reserve failure rolls back balance reservation", func(t *testing.T) {
		_, baseCache, _ := newInflightTestEnv(t, true, 60)
		cache := &failingScopeBillingCache{billingCache: baseCache, scopeErr: errors.New("redis scope down")}
		cfg := &config.Config{}
		cfg.Billing.InflightReservation = config.InflightReservationConfig{Enabled: true, TTLSeconds: 60}
		svc := service.NewBillingCacheService(cache, nil, nil, nil, nil, nil, cfg, nil)
		t.Cleanup(svc.Stop)

		user := &service.User{ID: 92}
		apiKey := &service.APIKey{ID: 19, UserID: user.ID, Quota: 10}
		require.NoError(t, baseCache.SetUserBalance(ctx, user.ID, 100))

		res, err := svc.ReserveFixedCharge(ctx, user, apiKey, nil, nil, 2.5)
		require.ErrorIs(t, err, service.ErrBillingServiceUnavailable)
		require.Nil(t, res)
		require.Equal(t, int64(0), inflightCount(t, baseCache, user.ID), "scope 预留失败后已登记的余额预留必须完整回滚")
	})
}

// P1-01: ReserveFixedCharge 同时为余额维度与 scope 维度（API Key / 订阅）续期，直至 HandlerDone 释放。
func TestReserveFixedCharge_RenewsBalanceAndScopesUntilHandlerDone(t *testing.T) {
	mr, cache, svc := newInflightTestEnv(t, true, 1)
	ctx := context.Background()
	user := &service.User{ID: 93}
	apiKey := &service.APIKey{ID: 29, UserID: user.ID, Quota: 10}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 100))

	res, err := svc.ReserveFixedCharge(ctx, user, apiKey, nil, nil, 2.0)
	require.NoError(t, err)
	require.NotNil(t, res)

	balZKey, _ := billingInflightKeys(user.ID)
	scopeZKey, _ := billingInflightScopeKeys("apikey:29")
	balScore1, err := mr.ZScore(balZKey, res.RequestID())
	require.NoError(t, err)
	scopeScore1, err := mr.ZScore(scopeZKey, res.RequestID())
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		balScore2, err1 := mr.ZScore(balZKey, res.RequestID())
		scopeScore2, err2 := mr.ZScore(scopeZKey, res.RequestID())
		return err1 == nil && err2 == nil && balScore2 > balScore1 && scopeScore2 > scopeScore1
	}, 2*time.Second, 50*time.Millisecond, "余额与 scope 预留均须自动续期")

	res.HandlerDone()
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
	scopeRemaining, err := cache.rdb.ZCard(ctx, scopeZKey).Result()
	require.NoError(t, err)
	require.Zero(t, scopeRemaining)
}

// P1-R5-02: HandlerDone 后若异步补偿任务仍持有引用并阻塞超过初始 TTL，
// 余额与 scope 维度的 Redis 续期必须持续保活，直到最后一个引用归还才停止续期并释放。
func TestReserveFixedCharge_ContinuesRenewingAfterHandlerDoneUntilLastRefReleased(t *testing.T) {
	mr, cache, svc := newInflightTestEnv(t, true, 1)
	ctx := context.Background()
	user := &service.User{ID: 94}
	apiKey := &service.APIKey{ID: 30, UserID: user.ID, Quota: 3.0}
	require.NoError(t, cache.SetUserBalance(ctx, user.ID, 3.0))

	res, err := svc.ReserveFixedCharge(ctx, user, apiKey, nil, nil, 2.0)
	require.NoError(t, err)
	require.NotNil(t, res)

	asyncDone := res.Acquire()
	res.HandlerDone() // Handler 先返回，异步补偿任务仍持有最后一个引用

	balZKey, _ := billingInflightKeys(user.ID)
	scopeZKey, _ := billingInflightScopeKeys("apikey:30")
	balScore1, err := mr.ZScore(balZKey, res.RequestID())
	require.NoError(t, err)
	scopeScore1, err := mr.ZScore(scopeZKey, res.RequestID())
	require.NoError(t, err)

	// 等待超过初始 1s TTL：余额与 scope 续期均须继续刷新，且并发第二笔 $2.0 请求仍被拒绝。
	time.Sleep(1300 * time.Millisecond)
	balScore2, err := mr.ZScore(balZKey, res.RequestID())
	require.NoError(t, err)
	scopeScore2, err := mr.ZScore(scopeZKey, res.RequestID())
	require.NoError(t, err)
	require.Greater(t, balScore2, balScore1, "HandlerDone 后异步引用持有期间余额预留仍须续期")
	require.Greater(t, scopeScore2, scopeScore1, "HandlerDone 后异步引用持有期间 scope 预留仍须续期")

	_, err = svc.ReserveFixedCharge(ctx, user, apiKey, nil, nil, 2.0)
	require.Error(t, err, "跨初始 TTL 后并发请求仍须看到被持有的预占")

	asyncDone()
	require.Equal(t, int64(0), inflightCount(t, cache, user.ID))
	scopeRemaining, err := cache.rdb.ZCard(ctx, scopeZKey).Result()
	require.NoError(t, err)
	require.Zero(t, scopeRemaining)
}
