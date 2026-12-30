//go:build unit

package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func rateCandidate(id int64, rate float64, now time.Time) Account {
	return Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive,
		Schedulable: true, Concurrency: 3, Priority: int(id), GroupIDs: []int64{7},
		Extra: map[string]any{UpstreamBillingProbeExtraKey: map[string]any{
			"status": "ok", "received_at": now.Add(-time.Minute).Format(time.RFC3339Nano),
			"fresh_until": now.Add(time.Minute).Format(time.RFC3339Nano),
			"data":        map[string]any{"billing_scope": "token", "effective_rate_multiplier": rate},
		}},
	}
}

func TestOpenAISchedulerRateFreshness(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name  string
		edit  func(map[string]any)
		valid bool
	}{
		{"received now", func(m map[string]any) { m["received_at"] = now.Format(time.RFC3339Nano) }, true},
		{"until now", func(m map[string]any) { m["fresh_until"] = now.Format(time.RFC3339Nano) }, true},
		{"future", func(m map[string]any) { m["received_at"] = now.Add(time.Nanosecond).Format(time.RFC3339Nano) }, false},
		{"expired", func(m map[string]any) { m["fresh_until"] = now.Add(-time.Nanosecond).Format(time.RFC3339Nano) }, false},
		{"failed probe", func(m map[string]any) { m["status"] = "failed" }, false},
		{"unsupported", func(m map[string]any) { m["status"] = "unsupported" }, false},
		{"missing", func(m map[string]any) { delete(m, "data") }, false},
		{"media", func(m map[string]any) { m["data"].(map[string]any)["billing_scope"] = "video" }, false},
		{"invalid", func(m map[string]any) { m["data"].(map[string]any)["effective_rate_multiplier"] = math.Inf(1) }, false},
		{"no effective rate", func(m map[string]any) { m["data"] = map[string]any{"resolved_rate_multiplier": 0.1} }, false},
		{"legacy", func(m map[string]any) { delete(m, "fresh_until"); m["next_probe_at"] = now.Format(time.RFC3339Nano) }, true},
		{"unbounded", func(m map[string]any) {
			delete(m, "fresh_until")
			m["next_probe_at"] = now.Add(48 * time.Hour).Format(time.RFC3339Nano)
		}, false},
		{"failed retry", func(m map[string]any) {
			delete(m, "fresh_until")
			m["status"] = "failed"
			m["next_probe_at"] = now.Format(time.RFC3339Nano)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := rateCandidate(1, 0.23, now)
			a.RateMultiplier = float64PtrForTest(0.9)
			tc.edit(a.Extra[UpstreamBillingProbeExtraKey].(map[string]any))
			for range 2 {
				freshRate, ok := openAIFreshUpstreamBillingRate(&a, now)
				require.Equal(t, tc.valid, ok)
				schedRate, schedOK := openAISchedulingRate(&a, now, float64PtrForTest(1))
				require.True(t, schedOK)
				if ok {
					require.Equal(t, 0.23, freshRate)
					require.Equal(t, 0.23, schedRate)
				} else {
					require.Equal(t, 0.9, schedRate)
				}
				a.Extra[UpstreamBillingProbeExtraKey] = OpenAISchedulingProbeProjection(&a)
			}
		})
	}
}

func TestOpenAISchedulerRateNeutralAndCoverage(t *testing.T) {
	now := time.Now()
	high, low, unknown := rateCandidate(1, 4, now), rateCandidate(2, 1, now), rateCandidate(3, 0, now.Add(-time.Hour))
	missing := rateCandidate(4, 0, now)
	missing.Extra = nil
	controls := OpenAISchedulerSettings{LowUpstreamRatePriorityEnabled: true, OAuthSchedulingRateMultiplier: float64PtrForTest(1)}
	// Unprobed OpenAI API key accounts fall back to BillingRateMultiplier() == 1.0,
	// so unknown/missing/low all sort before high(4) while keeping stable relative order.
	order := []*Account{&high, &unknown, &missing, &low}
	preferLowOpenAIRates(order, controls, false)
	require.Equal(t, []*Account{&unknown, &missing, &low, &high}, order)
	order = []*Account{&missing, &high}
	preferLowOpenAIRates(order, controls, false)
	require.Equal(t, &missing, order[0])
	calculate := func(accounts ...*Account) map[int64]float64 {
		var candidates []openAIAccountCandidateScore
		for _, a := range accounts {
			candidates = append(candidates, openAIAccountCandidateScore{account: a})
		}
		return openAIUpstreamCostAdjustments(candidates, now, float64PtrForTest(1))
	}
	// Equal effective rates (1.0 fallback vs 1.0 probed) stay exact no-op.
	require.Empty(t, calculate(&missing, &unknown, &low))
	// Fallback 1.0 vs probed 4.0 produces distinct adjustments.
	twoMixed := calculate(&missing, &high)
	require.Positive(t, twoMixed[missing.ID])
	require.Negative(t, twoMixed[high.ID])
	mixed := calculate(&missing, &unknown, &high)
	require.Zero(t, mixed[missing.ID])
	require.Negative(t, mixed[high.ID])
	require.Greater(t, mixed[missing.ID], mixed[high.ID])

	// Non-OpenAI accounts are neutral (no rate signal) and attenuate coverage.
	nonOpenAI1 := &Account{ID: 30, Platform: PlatformGrok, Type: AccountTypeAPIKey}
	nonOpenAI2 := &Account{ID: 31, Platform: PlatformAnthropic, Type: AccountTypeAPIKey}
	dense := calculate(&high, &low)
	sparse := calculate(&high, &low, nonOpenAI1, nonOpenAI2)
	require.Positive(t, dense[low.ID])
	require.Negative(t, dense[high.ID])
	require.Equal(t, dense[low.ID]/2, sparse[low.ID])
	require.Zero(t, sparse[nonOpenAI1.ID])
	require.Zero(t, sparse[nonOpenAI2.ID])
	zero := rateCandidate(5, 0, now)
	zeroFactors := calculate(&low, &zero)
	require.Equal(t, 0.5, zeroFactors[zero.ID])

	outlier := rateCandidate(6, 1e200, now)
	factors := calculate(&low, &high, &outlier)
	require.Zero(t, factors[high.ID])
	require.GreaterOrEqual(t, factors[outlier.ID], -0.5)
	low.Type = AccountTypeOAuth
	require.Empty(t, calculate(&low, &missing))
	rate, ok := openAISchedulingRate(&low, now, float64PtrForTest(0.07))
	require.True(t, ok)
	require.Equal(t, 0.07, rate)
	low.Platform = PlatformSeedace
	_, ok = openAISchedulingRate(&low, now, float64PtrForTest(0.07))
	require.False(t, ok)
}

func TestOpenAISchedulingRateFallbackAndModes(t *testing.T) {
	now := time.Now()
	for _, accountType := range []string{AccountTypeAPIKey, AccountTypeOAuth, AccountTypeSetupToken} {
		t.Run(accountType+" fallback without probe or override", func(t *testing.T) {
			account := &Account{ID: 1, Platform: PlatformOpenAI, Type: accountType}
			for _, tt := range []struct {
				configured *float64
				want       float64
				known      bool
			}{
				{float64PtrForTest(0.3), 0.3, true},
				{float64PtrForTest(0), 0, true},
				{nil, 1, true},
				{float64PtrForTest(-1), 1, true},
				{float64PtrForTest(math.NaN()), 0, false},
				{float64PtrForTest(math.Inf(1)), 0, false},
			} {
				account.RateMultiplier = tt.configured
				rate, ok := openAISchedulingRate(account, now, nil)
				require.Equal(t, tt.known, ok)
				if ok {
					require.Equal(t, tt.want, rate)
				}
			}
		})
	}

	oauth := &Account{ID: 1, Platform: PlatformOpenAI, Type: AccountTypeOAuth, RateMultiplier: float64PtrForTest(0.3)}
	for _, override := range []float64{0, 0.7} {
		o := override
		rate, ok := openAISchedulingRate(oauth, now, &o)
		require.True(t, ok)
		require.Equal(t, override, rate)
	}
	for _, override := range []float64{-1, math.NaN(), math.Inf(1)} {
		o := override
		rate, ok := openAISchedulingRate(oauth, now, &o)
		require.True(t, ok)
		require.Equal(t, 0.3, rate)
	}
	_, ok := openAISchedulingRate(nil, now, nil)
	require.False(t, ok)

	// Shared by legacy preferLowOpenAIRates and advanced openAIUpstreamCostAdjustments.
	for _, accountType := range []string{AccountTypeAPIKey, AccountTypeOAuth} {
		t.Run("shared/"+accountType, func(t *testing.T) {
			cheap := &Account{ID: 1, Platform: PlatformOpenAI, Type: accountType, RateMultiplier: float64PtrForTest(0.3)}
			expensive := &Account{ID: 2, Platform: PlatformOpenAI, Type: accountType, RateMultiplier: float64PtrForTest(0.8)}
			order := []*Account{expensive, cheap}
			preferLowOpenAIRates(order, OpenAISchedulerSettings{LowUpstreamRatePriorityEnabled: true, OAuthSchedulingRateMultiplier: nil}, false)
			require.Equal(t, []*Account{cheap, expensive}, order)

			factors := openAIUpstreamCostAdjustments([]openAIAccountCandidateScore{{account: cheap}, {account: expensive}}, now, nil)
			require.Greater(t, factors[cheap.ID], factors[expensive.ID])

			if accountType == AccountTypeOAuth {
				// Global OAuth override equalizes both OAuth accounts.
				order = []*Account{expensive, cheap}
				preferLowOpenAIRates(order, OpenAISchedulerSettings{LowUpstreamRatePriorityEnabled: true, OAuthSchedulingRateMultiplier: float64PtrForTest(0.7)}, false)
				require.Equal(t, []*Account{expensive, cheap}, order)
				require.Empty(t, openAIUpstreamCostAdjustments([]openAIAccountCandidateScore{{account: cheap}, {account: expensive}}, now, float64PtrForTest(0.7)))
			}
		})
	}
}

func TestOpenAIOAuthSchedulingRateRuntimePreservesExplicitClear(t *testing.T) {
	openAISchedulerControlsCache.Store(nil)
	defer openAISchedulerControlsCache.Store(nil)
	for _, tt := range []struct {
		name   string
		values map[string]string
		want   *float64
	}{
		{"absent", map[string]string{}, float64PtrForTest(1)},
		{"cleared", map[string]string{SettingKeyOpenAIOAuthSchedulingRateMultiplier: ""}, nil},
		{"zero", map[string]string{SettingKeyOpenAIOAuthSchedulingRateMultiplier: "0"}, float64PtrForTest(0)},
		{"override", map[string]string{SettingKeyOpenAIOAuthSchedulingRateMultiplier: "0.7"}, float64PtrForTest(0.7)},
		{"invalid falls back to nil", map[string]string{SettingKeyOpenAIOAuthSchedulingRateMultiplier: "-1"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			openAISchedulerControlsCache.Store(nil)
			svc := &OpenAIGatewayService{
				rateLimitService: &RateLimitService{settingService: &SettingService{
					settingRepo: &openAIAdvancedSchedulerSettingRepoStub{values: tt.values},
				}},
			}
			for range 2 {
				require.Equal(t, tt.want, svc.schedulerControls(context.Background()).OAuthSchedulingRateMultiplier)
			}
		})
	}
}

func rateGateway(t *testing.T, advanced, legacy, batch bool, weight string, accounts ...Account) *OpenAIGatewayService {
	t.Helper()
	rl := newOpenAIAdvancedSchedulerRateLimitService(strconv.FormatBool(advanced))
	t.Cleanup(resetOpenAIAdvancedSchedulerSettingCacheForTest)
	settings := rl.settingService.settingRepo.(*openAIAdvancedSchedulerSettingRepoStub).values
	settings["openai_low_upstream_rate_priority_enabled"] = strconv.FormatBool(legacy)
	settings["openai_advanced_scheduler_weight_upstream_cost"] = weight
	cfg := &config.Config{}
	cfg.Gateway.OpenAIWS.LBTopK = 1
	cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Priority = 1
	cfg.Gateway.Scheduling.LoadBatchEnabled = batch
	return &OpenAIGatewayService{cfg: cfg, accountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, rateLimitService: rl, concurrencyService: NewConcurrencyService(schedulerTestConcurrencyCache{})}
}

func selectRateCandidate(ctx context.Context, svc *OpenAIGatewayService, token bool) (*AccountSelectionResult, error) {
	groupID := int64(7)
	result, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, false, token)
	return result, err
}

func TestOpenAISchedulerRateModesAndScope(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name                           string
		advanced, legacy, batch, token bool
		weight                         string
		want                           int64
	}{
		{"legacy off", false, false, false, true, "100", 1},
		{"legacy", false, true, false, true, "", 2},
		{"legacy batch", false, true, true, true, "", 2},
		{"legacy non-token", false, true, true, false, "100", 1},
		{"advanced ignores legacy", true, true, true, true, "0", 1},
		{"advanced", true, false, true, true, "100", 2},
		{"advanced non-token", true, true, true, false, "100", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := rateGateway(t, tc.advanced, tc.legacy, tc.batch, tc.weight, rateCandidate(1, 2, now), rateCandidate(2, 0.01, now))
			result, err := selectRateCandidate(context.Background(), svc, tc.token)
			require.NoError(t, err)
			require.NotNil(t, result)
			defer result.ReleaseFunc()
			require.Equal(t, tc.want, result.Account.ID)
		})
	}
}

func TestOpenAISchedulerRateCompositeMediaAndProfit(t *testing.T) {
	for _, advanced := range []bool{false, true} {
		t.Run(fmt.Sprint(advanced), func(t *testing.T) {
			now := time.Now()
			a, b, c := rateCandidate(1, 2, now), rateCandidate(2, 0.01, now), rateCandidate(3, 0, now)
			c.Platform = PlatformGrok
			// Both platforms must support the same public model for this routing test.
			c.Credentials = map[string]any{"model_mapping": map[string]any{
				"gpt-test": "grok-4", "grok-imagine-video": "grok-imagine-video",
			}}
			sale := 1.75
			a.RateMultiplier = &sale
			b.RateMultiplier = &sale
			aCost, bCost := decimal.NewFromFloat(0.5), decimal.NewFromFloat(1.5)
			a.UpstreamCostMultiplier = &aCost
			b.UpstreamCostMultiplier = &bCost
			svc := rateGateway(t, advanced, true, true, "100", a, b, c)
			ctx := context.Background()
			group := Group{ID: 7, Platform: PlatformOpenAI, ProfitControlEnabled: true, RateMultiplier: 1}
			pick := func(ctx context.Context, want int64) {
				result, err := selectRateCandidate(ctx, svc, true)
				require.NoError(t, err)
				require.NotNil(t, result)
				defer result.ReleaseFunc()
				require.Equal(t, want, result.Account.ID)
			}
			gated := withProfitGate(WithProfitVetoBudget(ctx), &group, nil, now)
			pick(gated, 1)
			require.Equal(t, 1, ProfitVetoCount(gated))
			require.Equal(t, 1.0, group.RateMultiplier)
			require.Equal(t, 1.75, sale)
			require.Equal(t, "1.5", bCost.String())
			require.Equal(t, "0.5", aCost.String())
			pick(WithCompositeRouteDecision(ctx, 7, "gpt-test", CompositeRouteDecision{Matched: true, TargetPlatform: PlatformOpenAI}), 2)
			pick(WithCompositeRouteDecision(ctx, 7, "gpt-test", CompositeRouteDecision{Matched: true, TargetPlatform: PlatformGrok}), 3)
			pick(WithProfitControlSuppressed(ctx), 1)
			for _, model := range []string{"gpt-test", ""} {
				account, err := svc.SelectAccountForCountTokens(ctx, &group.ID, &group, model)
				require.NoError(t, err)
				require.Equal(t, int64(1), account.ID)
			}
			account, err := svc.SelectAccountForModelWithExclusions(ctx, &group.ID, "", "", nil)
			require.NoError(t, err)
			require.Equal(t, int64(1), account.ID)
			media, _, err := svc.SelectAccountWithSchedulerForCapability(ctx, &group.ID, "", "", "grok-imagine-video", nil, OpenAIUpstreamTransportHTTPSSE, OpenAIEndpointCapabilityGrokMediaGeneration, false, false, false, PlatformGrok)
			require.NoError(t, err)
			defer media.ReleaseFunc()
			require.Equal(t, c.ID, media.Account.ID)
		})
	}
}

// Track real slot identities, not just totals: a duplicate release must not
// cancel out a leak on another request.
type rateSlotCache struct {
	schedulerTestConcurrencyCache
	mu             sync.Mutex
	held           map[string]int64
	limits         []int
	releaseCalls   int
	badRelease     bool
	acquireResults []bool
	acquireCalls   int
}

func (c *rateSlotCache) AcquireAccountSlot(_ context.Context, id int64, limit int, key string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.limits = append(c.limits, limit)
	c.acquireCalls++
	acquired := true
	if c.acquireCalls <= len(c.acquireResults) {
		acquired = c.acquireResults[c.acquireCalls-1]
	}
	if acquired {
		c.held[key] = id
	}
	return acquired, nil
}
func (c *rateSlotCache) ReleaseAccountSlot(_ context.Context, id int64, key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.releaseCalls++
	if c.held[key] != id {
		c.badRelease = true
	}
	delete(c.held, key)
	return nil
}

type rateDBRepo struct {
	schedulerTestOpenAIAccountRepo
	fresh        *Account
	err          error
	calls        map[int64]int
	nilAtCall    map[int]bool
	errorsAtCall map[int]error
}

func (r *rateDBRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if id != 2 {
		return r.schedulerTestOpenAIAccountRepo.GetByID(ctx, id)
	}
	if r.calls == nil {
		r.calls = make(map[int64]int)
	}
	r.calls[id]++
	call := r.calls[id]
	if r.nilAtCall[call] {
		return nil, nil
	}
	if err := r.errorsAtCall[call]; err != nil {
		return nil, err
	}
	if r.err != nil {
		return nil, r.err
	}
	if r.fresh == nil {
		return nil, ErrAccountNotFound
	}
	copy := *r.fresh
	return &copy, nil
}

func TestOpenAISchedulerRateRecheckReleasesSlots(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	for _, advanced := range []bool{false, true} {
		for _, test := range []string{"db", "disabled", "platform", "removed", "moved", "capability", "limit", "profit"} {
			t.Run(fmt.Sprintf("advanced=%t/%s", advanced, test), func(t *testing.T) {
				now := time.Now()
				a, b := rateCandidate(1, 3, now), rateCandidate(2, 0.02, now)
				cost := decimal.NewFromFloat(0.5)
				a.UpstreamCostMultiplier = &cost
				b.UpstreamCostMultiplier = &cost
				b.Extra[UpstreamBillingProbeExtraKey].(map[string]any)["raw_response"] = "sensitive-test-probe"
				b.Credentials = map[string]any{"api_key": "sensitive-test-key"}
				svc := rateGateway(t, advanced, true, true, "100", a, b)
				svc.cfg.Gateway.OpenAIWS.LBTopK = 2
				// Attempt the cheap account first without a random top-K draw.
				fresh := b
				dbErr := errors.New("sensitive-test-db-detail")
				repo := rateDBRepo{schedulerTestOpenAIAccountRepo: svc.accountRepo.(schedulerTestOpenAIAccountRepo), fresh: &fresh}
				switch test {
				case "db":
					repo.err = dbErr
				case "disabled":
					fresh.Schedulable = false
				case "platform":
					fresh.Platform = PlatformGrok
				case "removed":
					fresh.GroupIDs = nil
				case "moved":
					fresh.GroupIDs = []int64{9}
				case "capability":
					fresh.Credentials = map[string]any{"openai_capabilities": []string{"embeddings"}}
				case "limit":
					fresh.Concurrency = 1
				case "profit":
					expensive := decimal.NewFromInt(2)
					fresh.UpstreamCostMultiplier = &expensive
				}
				svc.accountRepo = &repo
				if test == "profit" {
					svc.schedulerSnapshot = &SchedulerSnapshotService{cache: &openAISnapshotCacheStub{
						snapshotAccounts: []*Account{&b, &a},
						accountsByID:     map[int64]*Account{a.ID: &a, b.ID: &b},
					}}
				}
				cache := &rateSlotCache{held: map[string]int64{}}
				svc.concurrencyService = NewConcurrencyService(cache)
				ctx := WithProfitVetoBudget(withProfitGate(context.Background(), &Group{ID: 7, Platform: PlatformOpenAI, RateMultiplier: 1, ProfitControlEnabled: true}, nil, now))
				var result *AccountSelectionResult
				var err error
				if advanced {
					id := int64(7)
					req := OpenAIAccountScheduleRequest{GroupID: &id, UseUpstreamTokenCost: true, Controls: svc.schedulerControls(ctx), RequiredCapability: OpenAIEndpointCapabilityChatCompletions, RequestedModel: "gpt-test", RequiredTransport: OpenAIUpstreamTransportAny}
					scheduler := defaultOpenAIAccountScheduler{service: svc}
					result, _, err = scheduler.tryAcquireOpenAISelectionOrder(ctx, req, []openAIAccountCandidateScore{{account: &b}, {account: &a}})
				} else {
					result, err = selectRateCandidate(ctx, svc, true)
				}
				if test == "db" {
					require.Nil(t, result)
					require.ErrorIs(t, err, dbErr)
					require.NotErrorIs(t, err, ErrNoAvailableAccounts)
					require.Equal(t, []int{3}, cache.limits)
					require.Empty(t, cache.held)
					require.Equal(t, 1, cache.releaseCalls)
					require.False(t, cache.badRelease)
					return
				}
				require.NoError(t, err)
				require.NotNil(t, result)
				require.True(t, result.Acquired)
				if test == "limit" {
					require.Equal(t, b.ID, result.Account.ID)
					require.Equal(t, []int{3, 1}, cache.limits)
				} else {
					require.Equal(t, a.ID, result.Account.ID)
					require.Equal(t, []int{3, 3}, cache.limits)
				}
				if test == "profit" {
					require.Equal(t, 1, ProfitVetoCount(ctx))
				}
				require.Len(t, cache.held, 1)
				result.ReleaseFunc()
				require.Empty(t, cache.held)
				require.False(t, cache.badRelease)
			})
		}
	}
	require.NotContains(t, logs.String(), "sensitive-test-")
}

func TestOpenAISchedulerRateWaitPlanRecheckDBError(t *testing.T) {
	b := rateCandidate(2, 0.02, time.Now())
	svc := rateGateway(t, true, false, true, "100", b)
	dbErr := errors.New("wait-plan-db-error")
	repo := &rateDBRepo{
		schedulerTestOpenAIAccountRepo: svc.accountRepo.(schedulerTestOpenAIAccountRepo),
		errorsAtCall:                   map[int]error{1: ErrAccountNotFound, 2: dbErr},
	}
	svc.accountRepo = repo
	cache := &rateSlotCache{held: map[string]int64{}, acquireResults: []bool{false, true}}
	svc.concurrencyService = NewConcurrencyService(cache)
	ctx := context.Background()
	groupID := int64(7)

	result, decision, err := svc.SelectAccountWithSchedulerForCapability(ctx, &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, false, true)

	require.Nil(t, result)
	require.ErrorIs(t, err, dbErr)
	require.NotErrorIs(t, err, ErrNoAvailableAccounts)
	require.ErrorContains(t, err, "recheck OpenAI selection")
	require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
	require.Equal(t, 2, cache.acquireCalls)
	require.Equal(t, []int{3, 3}, cache.limits)
	require.Equal(t, 2, repo.calls[b.ID])
	require.Empty(t, cache.held)
	require.Equal(t, 1, cache.releaseCalls)
	require.False(t, cache.badRelease)
}

func TestOpenAISchedulerRateAdvancedPublicDBErrorReleasesSlot(t *testing.T) {
	b := rateCandidate(2, 0.02, time.Now())
	svc := rateGateway(t, true, false, true, "100", b)
	dbErr := errors.New("advanced-public-db-error")
	repo := &rateDBRepo{
		schedulerTestOpenAIAccountRepo: svc.accountRepo.(schedulerTestOpenAIAccountRepo),
		err:                            dbErr,
	}
	svc.accountRepo = repo
	cache := &rateSlotCache{held: map[string]int64{}}
	svc.concurrencyService = NewConcurrencyService(cache)
	ctx := context.Background()
	groupID := int64(7)

	result, decision, err := svc.SelectAccountWithSchedulerForCapability(ctx, &groupID, "", "", "gpt-test", nil, OpenAIUpstreamTransportAny, OpenAIEndpointCapabilityChatCompletions, false, false, true)

	require.Nil(t, result)
	require.ErrorIs(t, err, dbErr)
	require.NotErrorIs(t, err, ErrNoAvailableAccounts)
	require.ErrorContains(t, err, "confirm OpenAI selection")
	require.Equal(t, openAIAccountScheduleLayerLoadBalance, decision.Layer)
	require.Equal(t, 1, cache.acquireCalls)
	require.Equal(t, []int{3}, cache.limits)
	require.Equal(t, 1, repo.calls[b.ID])
	require.Empty(t, cache.held)
	require.Equal(t, 1, cache.releaseCalls)
	require.False(t, cache.badRelease)
}
