package service

import (
	"context"
	"encoding/json"
	"math"
	"runtime"
	"sync"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type quickAmountsGroupRepoStub struct {
	GroupRepository
	groups map[int64]*Group
}

func (r *quickAmountsGroupRepoStub) GetByID(_ context.Context, id int64) (*Group, error) {
	if g, ok := r.groups[id]; ok {
		return g, nil
	}
	return nil, ErrGroupNotFound
}

func TestPaymentConfigQuickAmountsAndCustomSwitchDefaults(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("defaults when unconfigured", func(t *testing.T) {
		t.Parallel()
		repo := &paymentConfigSettingRepoStub{values: map[string]string{}}
		svc := &PaymentConfigService{settingRepo: repo}

		cfg, err := svc.GetPaymentConfig(ctx)
		require.NoError(t, err)
		require.Equal(t, []float64{10, 50, 100, 500}, cfg.QuickAmounts)
		require.False(t, cfg.CustomAmountEnabled)

		raw, err := json.Marshal(cfg)
		require.NoError(t, err)
		var decoded map[string]any
		require.NoError(t, json.Unmarshal(raw, &decoded))
		require.Equal(t, []any{float64(10), float64(50), float64(100), float64(500)}, decoded["quick_amounts"])
		require.Equal(t, false, decoded["custom_amount_enabled"])
	})

	t.Run("explicit empty array stays non-nil empty array", func(t *testing.T) {
		t.Parallel()
		repo := &paymentConfigSettingRepoStub{values: map[string]string{
			SettingQuickAmounts:        "[]",
			SettingCustomAmountEnabled: "true",
		}}
		svc := &PaymentConfigService{settingRepo: repo}

		cfg, err := svc.GetPaymentConfig(ctx)
		require.NoError(t, err)
		require.NotNil(t, cfg.QuickAmounts)
		require.Empty(t, cfg.QuickAmounts)
		require.True(t, cfg.CustomAmountEnabled)

		raw, err := json.Marshal(cfg)
		require.NoError(t, err)
		require.Contains(t, string(raw), `"quick_amounts":[]`)
	})

	t.Run("corrupted or null stored quick amounts fall back to defaults", func(t *testing.T) {
		t.Parallel()
		svc := &PaymentConfigService{}
		for _, raw := range []string{"", "   ", "null", "not-json", "[0,-5]"} {
			cfg := svc.parsePaymentConfig(map[string]string{SettingQuickAmounts: raw})
			require.Equal(t, []float64{10, 50, 100, 500}, cfg.QuickAmounts, "raw=%q", raw)
		}
	})
}

func TestUpdatePaymentConfigQuickAmountsValidationAndPersistence(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("normalizes deduplicates sorts persists and triggers cache invalidation", func(t *testing.T) {
		t.Parallel()
		repo := &paymentConfigSettingRepoStub{values: map[string]string{}}
		invalidations := 0
		svc := &PaymentConfigService{
			settingRepo: repo,
			onUpdate:    func() { invalidations++ },
		}

		input := []float64{500, 10, 50, 10.0, 100.5, 50, 19.99}
		custom := true
		err := svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
			QuickAmounts:        &input,
			CustomAmountEnabled: &custom,
		})
		require.NoError(t, err)
		require.Equal(t, "[10,19.99,50,100.5,500]", repo.values[SettingQuickAmounts])
		require.Equal(t, "true", repo.values[SettingCustomAmountEnabled])
		require.Equal(t, 1, invalidations)

		cfg, err := svc.GetPaymentConfig(ctx)
		require.NoError(t, err)
		require.Equal(t, []float64{10, 19.99, 50, 100.5, 500}, cfg.QuickAmounts)
		require.True(t, cfg.CustomAmountEnabled)
	})

	t.Run("allows empty quick amounts when custom amount enabled", func(t *testing.T) {
		t.Parallel()
		repo := &paymentConfigSettingRepoStub{values: map[string]string{}}
		svc := &PaymentConfigService{settingRepo: repo}

		empty := []float64{}
		custom := true
		err := svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
			QuickAmounts:        &empty,
			CustomAmountEnabled: &custom,
		})
		require.NoError(t, err)
		require.Equal(t, "[]", repo.values[SettingQuickAmounts])
		require.Equal(t, "true", repo.values[SettingCustomAmountEnabled])

		cfg, err := svc.GetPaymentConfig(ctx)
		require.NoError(t, err)
		require.NotNil(t, cfg.QuickAmounts)
		require.Empty(t, cfg.QuickAmounts)
		require.True(t, cfg.CustomAmountEnabled)
	})

	t.Run("rejects invalid items and over-limit length", func(t *testing.T) {
		t.Parallel()
		repo := &paymentConfigSettingRepoStub{values: map[string]string{}}
		svc := &PaymentConfigService{settingRepo: repo}

		overLimit := make([]float64, 21)
		for i := range overLimit {
			overLimit[i] = float64(i + 1)
		}

		cases := []struct {
			name   string
			values []float64
		}{
			{"over 20 items", overLimit},
			{"zero value", []float64{0, 10}},
			{"negative value", []float64{-10, 50}},
			{"NaN value", []float64{math.NaN(), 50}},
			{"positive Inf", []float64{math.Inf(1), 50}},
			{"negative Inf", []float64{math.Inf(-1), 50}},
			{"3 decimal places", []float64{10.001}},
			{"sub-cent positive", []float64{0.005}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				vals := tc.values
				err := svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{QuickAmounts: &vals})
				require.Error(t, err)
				require.Equal(t, 400, infraerrors.Code(err))
				require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(err))
			})
		}
	})

	t.Run("rejects disabling both custom amount and quick amounts", func(t *testing.T) {
		t.Parallel()

		// 1. Both empty and disabled in same request
		repo1 := &paymentConfigSettingRepoStub{values: map[string]string{}}
		svc1 := &PaymentConfigService{settingRepo: repo1}
		empty := []float64{}
		customFalse := false
		err := svc1.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
			QuickAmounts:        &empty,
			CustomAmountEnabled: &customFalse,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(err))

		// 2. Clearing quick amounts when custom amount is unset (defaults to false)
		repo2 := &paymentConfigSettingRepoStub{values: map[string]string{}}
		svc2 := &PaymentConfigService{settingRepo: repo2}
		err = svc2.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
			QuickAmounts: &empty,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(err))

		// 3. Turning off custom amount when stored quick amounts is empty
		repo3 := &paymentConfigSettingRepoStub{values: map[string]string{
			SettingQuickAmounts:        "[]",
			SettingCustomAmountEnabled: "true",
		}}
		svc3 := &PaymentConfigService{settingRepo: repo3}
		err = svc3.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
			CustomAmountEnabled: &customFalse,
		})
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(err))
		require.Equal(t, "true", repo3.values[SettingCustomAmountEnabled])
	})

	t.Run("omitted fields remain preserved", func(t *testing.T) {
		t.Parallel()
		repo := &paymentConfigSettingRepoStub{values: map[string]string{
			SettingQuickAmounts:        "[25,100]",
			SettingCustomAmountEnabled: "true",
		}}
		svc := &PaymentConfigService{settingRepo: repo}
		enabled := true
		require.NoError(t, svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{Enabled: &enabled}))
		require.Equal(t, "[25,100]", repo.values[SettingQuickAmounts])
		require.Equal(t, "true", repo.values[SettingCustomAmountEnabled])
	})
}

func TestValidateOrderInputAndCreateOrderQuickAmountsEnforcement(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	t.Run("custom disabled allows matching quick amounts and rejects non-matching", func(t *testing.T) {
		t.Parallel()
		svc := &PaymentService{}
		cfg := &PaymentConfig{
			Enabled:             true,
			MinAmount:           1,
			MaxAmount:           1000,
			QuickAmounts:        []float64{10, 19.9, 50, 500},
			CustomAmountEnabled: false,
		}

		for _, okAmt := range []float64{10, 10.00, 19.9, 19.90, 50, 500} {
			plan, err := svc.validateOrderInput(ctx, CreateOrderRequest{
				OrderType: payment.OrderTypeBalance,
				Amount:    okAmt,
			}, cfg)
			require.NoError(t, err, "amount=%v should be allowed", okAmt)
			require.Nil(t, plan)
		}

		for _, badAmt := range []float64{25, 10.01, 10.001, 19.91, 999, 1500} {
			_, err := svc.validateOrderInput(ctx, CreateOrderRequest{
				OrderType: payment.OrderTypeBalance,
				Amount:    badAmt,
			}, cfg)
			require.Error(t, err, "amount=%v should be rejected", badAmt)
			require.Equal(t, 400, infraerrors.Code(err))
			require.Equal(t, "CUSTOM_AMOUNT_DISABLED", infraerrors.Reason(err), "amount=%v", badAmt)
		}

		// Matching quick amount still respects global [MinAmount, MaxAmount]
		restrictedCfg := &PaymentConfig{
			Enabled:             true,
			MinAmount:           20,
			MaxAmount:           100,
			QuickAmounts:        []float64{10, 50, 500},
			CustomAmountEnabled: false,
		}
		_, err := svc.validateOrderInput(ctx, CreateOrderRequest{
			OrderType: payment.OrderTypeBalance,
			Amount:    500,
		}, restrictedCfg)
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "INVALID_AMOUNT", infraerrors.Reason(err))
	})

	t.Run("custom enabled allows arbitrary valid amounts within min/max", func(t *testing.T) {
		t.Parallel()
		svc := &PaymentService{}
		cfg := &PaymentConfig{
			Enabled:             true,
			MinAmount:           5,
			MaxAmount:           500,
			QuickAmounts:        []float64{10, 50},
			CustomAmountEnabled: true,
		}

		for _, amt := range []float64{5, 25.5, 37.99, 500} {
			_, err := svc.validateOrderInput(ctx, CreateOrderRequest{
				OrderType: payment.OrderTypeBalance,
				Amount:    amt,
			}, cfg)
			require.NoError(t, err, "amount=%v should be allowed when custom enabled", amt)
		}

		for _, outOfRange := range []float64{4.99, 500.01} {
			_, err := svc.validateOrderInput(ctx, CreateOrderRequest{
				OrderType: payment.OrderTypeBalance,
				Amount:    outOfRange,
			}, cfg)
			require.Error(t, err)
			require.Equal(t, "INVALID_AMOUNT", infraerrors.Reason(err))
		}
	})

	t.Run("CreateOrder rejects non-quick balance order without creating DB record", func(t *testing.T) {
		client := newPaymentConfigServiceTestClient(t)
		repo := &paymentConfigSettingRepoStub{values: map[string]string{
			SettingPaymentEnabled:      "true",
			SettingQuickAmounts:        "[10,50,100]",
			SettingCustomAmountEnabled: "false",
		}}
		cfgSvc := NewPaymentConfigService(client, repo, nil)
		paySvc := &PaymentService{
			entClient:     client,
			configService: cfgSvc,
		}

		resp, err := paySvc.CreateOrder(ctx, CreateOrderRequest{
			UserID:      1,
			OrderType:   payment.OrderTypeBalance,
			PaymentType: payment.TypeAlipay,
			Amount:      35,
		})
		require.Nil(t, resp)
		require.Error(t, err)
		require.Equal(t, 400, infraerrors.Code(err))
		require.Equal(t, "CUSTOM_AMOUNT_DISABLED", infraerrors.Reason(err))

		count, countErr := client.PaymentOrder.Query().Count(ctx)
		require.NoError(t, countErr)
		require.Equal(t, 0, count)
	})

	t.Run("subscription order is unaffected by custom_amount_enabled=false and quick_amounts", func(t *testing.T) {
		client := newPaymentConfigServiceTestClient(t)
		plan, err := client.SubscriptionPlan.Create().
			SetGroupID(77).
			SetName("Pro Monthly").
			SetPrice(29.99).
			SetValidityDays(30).
			SetValidityUnit("days").
			SetForSale(true).
			Save(ctx)
		require.NoError(t, err)

		cfgSvc := NewPaymentConfigService(client, &paymentConfigSettingRepoStub{values: map[string]string{}}, nil)
		groupRepo := &quickAmountsGroupRepoStub{
			groups: map[int64]*Group{
				77: {
					ID:               77,
					Name:             "Pro Group",
					Status:           payment.EntityStatusActive,
					SubscriptionType: SubscriptionTypeSubscription,
				},
			},
		}
		paySvc := &PaymentService{
			entClient:     client,
			configService: cfgSvc,
			groupRepo:     groupRepo,
		}

		gotPlan, err := paySvc.validateOrderInput(ctx, CreateOrderRequest{
			OrderType:   payment.OrderTypeSubscription,
			PaymentType: payment.TypeAlipay,
			PlanID:      int64(plan.ID),
			Amount:      0,
		}, &PaymentConfig{
			Enabled:             true,
			SubscriptionEnabled: true,
			QuickAmounts:        []float64{10, 50},
			CustomAmountEnabled: false,
		})
		require.NoError(t, err)
		require.NotNil(t, gotPlan)
		require.Equal(t, plan.ID, gotPlan.ID)
	})
}

type concurrentSettingRepoStub struct {
	mu     sync.RWMutex
	values map[string]string
}

func (s *concurrentSettingRepoStub) Get(context.Context, string) (*Setting, error) { return nil, nil }
func (s *concurrentSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.values[key], nil
}
func (s *concurrentSettingRepoStub) Set(context.Context, string, string) error { return nil }
func (s *concurrentSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	s.mu.RLock()
	out := make(map[string]string, len(keys))
	for _, key := range keys {
		out[key] = s.values[key]
	}
	s.mu.RUnlock()
	// Yield to maximize interleaving window if caller failed to serialize.
	runtime.Gosched()
	return out, nil
}
func (s *concurrentSettingRepoStub) SetMultiple(_ context.Context, values map[string]string) error {
	runtime.Gosched()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = map[string]string{}
	}
	for key, value := range values {
		s.values[key] = value
	}
	return nil
}
func (s *concurrentSettingRepoStub) GetAll(context.Context) (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string]string, len(s.values))
	for k, v := range s.values {
		out[k] = v
	}
	return out, nil
}
func (s *concurrentSettingRepoStub) Delete(context.Context, string) error { return nil }

type txSettingRepoStub struct {
	concurrentSettingRepoStub
	txMu        sync.Mutex
	lastLockKey string
	lastKeys    []string
	txCalls     int
}

func (s *txSettingRepoStub) RunSettingsUpdateTx(
	_ context.Context,
	lockKey string,
	keys []string,
	fn func(stored map[string]string) (map[string]string, error),
) error {
	s.txMu.Lock()
	defer s.txMu.Unlock()
	s.txCalls++
	s.lastLockKey = lockKey
	s.lastKeys = append([]string(nil), keys...)

	stored := make(map[string]string, len(keys))
	s.mu.RLock()
	for _, k := range keys {
		stored[k] = s.values[k]
	}
	s.mu.RUnlock()

	updates, err := fn(stored)
	if err != nil {
		return err
	}
	if len(updates) > 0 {
		s.mu.Lock()
		if s.values == nil {
			s.values = map[string]string{}
		}
		for k, v := range updates {
			s.values[k] = v
		}
		s.mu.Unlock()
	}
	return nil
}

func TestUpdatePaymentConfig_ConcurrentQuickAmountsAndCustomToggleNeverCorruptsState(t *testing.T) {
	ctx := context.Background()

	t.Run("concurrent A(clear+enable) and B(disable only) never produces empty+disabled", func(t *testing.T) {
		for round := 0; round < 40; round++ {
			repo := &concurrentSettingRepoStub{values: map[string]string{
				SettingQuickAmounts:        "[10,50,100,500]",
				SettingCustomAmountEnabled: "false",
			}}
			svc := &PaymentConfigService{settingRepo: repo}

			start := make(chan struct{})
			var wg sync.WaitGroup
			var errA, errB error

			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				empty := []float64{}
				enable := true
				errA = svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
					QuickAmounts:        &empty,
					CustomAmountEnabled: &enable,
				})
			}()
			go func() {
				defer wg.Done()
				<-start
				disable := false
				errB = svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
					CustomAmountEnabled: &disable,
				})
			}()

			close(start)
			wg.Wait()

			require.NoError(t, errA, "round %d: A(clear+enable) must always be valid", round)
			if errB != nil {
				require.Equal(t, 400, infraerrors.Code(errB))
				require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(errB))
			}

			cfg, err := svc.GetPaymentConfig(ctx)
			require.NoError(t, err)
			require.False(t, len(cfg.QuickAmounts) == 0 && !cfg.CustomAmountEnabled,
				"round %d: illegal persisted state quick_amounts=[] && custom_amount_enabled=false", round)
		}
	})

	t.Run("concurrent A(clear only) and B(disable only) from enabled state allows exactly one", func(t *testing.T) {
		for round := 0; round < 40; round++ {
			repo := &concurrentSettingRepoStub{values: map[string]string{
				SettingQuickAmounts:        "[10,50]",
				SettingCustomAmountEnabled: "true",
			}}
			svc := &PaymentConfigService{settingRepo: repo}

			start := make(chan struct{})
			var wg sync.WaitGroup
			var errA, errB error

			wg.Add(2)
			go func() {
				defer wg.Done()
				<-start
				empty := []float64{}
				errA = svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
					QuickAmounts: &empty,
				})
			}()
			go func() {
				defer wg.Done()
				<-start
				disable := false
				errB = svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
					CustomAmountEnabled: &disable,
				})
			}()

			close(start)
			wg.Wait()

			// Exactly one must succeed and the other must fail with INVALID_QUICK_AMOUNTS.
			require.True(t, (errA == nil) != (errB == nil),
				"round %d: expected exactly one success, got errA=%v errB=%v", round, errA, errB)
			if errA != nil {
				require.Equal(t, 400, infraerrors.Code(errA))
				require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(errA))
			}
			if errB != nil {
				require.Equal(t, 400, infraerrors.Code(errB))
				require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(errB))
			}

			cfg, err := svc.GetPaymentConfig(ctx)
			require.NoError(t, err)
			require.False(t, len(cfg.QuickAmounts) == 0 && !cfg.CustomAmountEnabled,
				"round %d: illegal persisted state quick_amounts=[] && custom_amount_enabled=false", round)
		}
	})

	t.Run("uses TransactionalSettingWriter with advisory lock key and skips onUpdate on failure", func(t *testing.T) {
		repo := &txSettingRepoStub{
			concurrentSettingRepoStub: concurrentSettingRepoStub{
				values: map[string]string{
					SettingQuickAmounts:        "[]",
					SettingCustomAmountEnabled: "true",
				},
			},
		}
		invalidations := 0
		svc := &PaymentConfigService{
			settingRepo: repo,
			onUpdate:    func() { invalidations++ },
		}

		disable := false
		err := svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
			CustomAmountEnabled: &disable,
		})
		require.Error(t, err)
		require.Equal(t, "INVALID_QUICK_AMOUNTS", infraerrors.Reason(err))
		require.Equal(t, 1, repo.txCalls)
		require.Equal(t, paymentConfigUpdateAdvisoryLockKey, repo.lastLockKey)
		require.ElementsMatch(t, []string{SettingQuickAmounts, SettingCustomAmountEnabled}, repo.lastKeys)
		require.Equal(t, 0, invalidations)

		validAmounts := []float64{25, 100}
		err = svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{
			QuickAmounts:        &validAmounts,
			CustomAmountEnabled: &disable,
		})
		require.NoError(t, err)
		require.Equal(t, 2, repo.txCalls)
		require.Equal(t, 1, invalidations)
		require.Equal(t, "[25,100]", repo.values[SettingQuickAmounts])
		require.Equal(t, "false", repo.values[SettingCustomAmountEnabled])
	})
}
