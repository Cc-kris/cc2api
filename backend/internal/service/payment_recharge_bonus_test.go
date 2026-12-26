//go:build unit

package service

import (
	"context"
	"testing"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func TestNormalizeRechargeBonusModeAndValidation(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"":           RechargeBonusModeBonus,
		"bonus":      RechargeBonusModeBonus,
		" Discount ": RechargeBonusModeDiscount,
	} {
		mode, ok := NormalizeRechargeBonusMode(raw)
		require.True(t, ok, raw)
		require.Equal(t, want, mode)
	}
	mode, ok := NormalizeRechargeBonusMode("cashback")
	require.False(t, ok)
	require.Equal(t, RechargeBonusModeBonus, mode)

	tiers := []RechargeBonusTier{{MinAmount: 100, BonusPercent: 20}, {MinAmount: 500, BonusPercent: 100}}
	require.NoError(t, ValidateRechargeBonusTiersForMode(RechargeBonusModeBonus, tiers))
	require.Error(t, ValidateRechargeBonusTiersForMode(RechargeBonusModeDiscount, tiers))
	require.NoError(t, ValidateRechargeBonusTiersForMode(RechargeBonusModeDiscount, tiers[:1]))
}

func TestQuoteRechargeBonusModesAndFailSafe(t *testing.T) {
	t.Parallel()
	tiers := []RechargeBonusTier{{MinAmount: 100, BonusPercent: 20}, {MinAmount: 500, BonusPercent: 50}}

	// bonus mode
	cfg := &PaymentConfig{BalanceRechargeMultiplier: 0.14, RechargeBonusTiers: tiers, RechargeBonusMode: RechargeBonusModeBonus}
	q := quoteRechargeBonus(cfg, 1000, "CNY")
	require.Equal(t, rechargeBonusQuote{PayBase: 1000, Credited: 210, Bonus: 70, Percent: 50}, q)

	// discount mode
	cfg.RechargeBonusMode = RechargeBonusModeDiscount
	q = quoteRechargeBonus(cfg, 200, "CNY")
	require.Equal(t, rechargeBonusQuote{PayBase: 160, Credited: 28, Bonus: 5.6, Percent: 20}, q)

	// currency fraction digits rounding (JPY=0, USD=2)
	cfgCur := &PaymentConfig{
		BalanceRechargeMultiplier: 1,
		RechargeBonusTiers:        []RechargeBonusTier{{MinAmount: 1, BonusPercent: 15}},
		RechargeBonusMode:         RechargeBonusModeDiscount,
	}
	require.Equal(t, 85.85, quoteRechargeBonus(cfgCur, 101, "USD").PayBase)
	require.Equal(t, 86.0, quoteRechargeBonus(cfgCur, 101, "JPY").PayBase)

	// runtime fail-safe when historical discount >= 100
	cfgBad := &PaymentConfig{
		BalanceRechargeMultiplier: 1,
		RechargeBonusTiers:        []RechargeBonusTier{{MinAmount: 1, BonusPercent: 100}},
		RechargeBonusMode:         RechargeBonusModeDiscount,
	}
	require.Equal(t, rechargeBonusQuote{PayBase: 100, Credited: 100}, quoteRechargeBonus(cfgBad, 100, "USD"))
}

func TestAffiliateRebateBaseAmountExcludesBonus(t *testing.T) {
	t.Parallel()
	require.Equal(t, 100.0, affiliateRebateBaseAmount(&dbent.PaymentOrder{
		OrderType: payment.OrderTypeBalance, Amount: 120, BonusAmount: 20,
	}))
	require.Equal(t, 50.0, affiliateRebateBaseAmount(&dbent.PaymentOrder{
		OrderType: payment.OrderTypeSubscription, Amount: 50,
	}))
	require.Equal(t, 0.0, affiliateRebateBaseAmount(&dbent.PaymentOrder{
		OrderType: payment.OrderTypeBalance, Amount: 10, BonusAmount: 30,
	}))
}

func TestUpdatePaymentConfig_PresenceUpdatesCrossValidationAnd6DecimalMultiplier(t *testing.T) {
	ctx := context.Background()

	t.Run("omitted fields are never cleared (R41)", func(t *testing.T) {
		repo := &paymentConfigSettingRepoStub{values: map[string]string{
			SettingEnabledPaymentTypes:               "alipay,wxpay",
			SettingPaymentVisibleMethodAlipayEnabled: "true",
			SettingPaymentVisibleMethodAlipaySource:  "alipay",
			SettingRechargeBonusTiers:                `[{"min_amount":100,"bonus_percent":20}]`,
			SettingRechargeBonusMode:                 "bonus",
			SettingRechargeBonusNotice:               "keep notice",
		}}
		svc := &PaymentConfigService{settingRepo: repo}
		enabled := true
		require.NoError(t, svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{Enabled: &enabled}))
		require.Equal(t, "alipay,wxpay", repo.values[SettingEnabledPaymentTypes])
		require.Equal(t, "true", repo.values[SettingPaymentVisibleMethodAlipayEnabled])
		require.Equal(t, "keep notice", repo.values[SettingRechargeBonusNotice])
		require.Equal(t, `[{"min_amount":100,"bonus_percent":20}]`, repo.values[SettingRechargeBonusTiers])
	})

	t.Run("cross-validates stored tiers and mode", func(t *testing.T) {
		repo := &paymentConfigSettingRepoStub{values: map[string]string{
			SettingRechargeBonusTiers: `[{"min_amount":100,"bonus_percent":100}]`,
		}}
		svc := &PaymentConfigService{settingRepo: repo}
		discount := "discount"
		err := svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{RechargeBonusMode: &discount})
		require.Error(t, err)
		require.Equal(t, "INVALID_RECHARGE_BONUS_TIERS", infraerrors.Reason(err))

		badMode := "invalid_mode"
		err = svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{RechargeBonusMode: &badMode})
		require.Error(t, err)
		require.Equal(t, "INVALID_RECHARGE_BONUS_MODE", infraerrors.Reason(err))
	})

	t.Run("balance recharge multiplier allows up to 6 decimals and trims trailing zeros", func(t *testing.T) {
		repo := &paymentConfigSettingRepoStub{values: map[string]string{}}
		svc := &PaymentConfigService{settingRepo: repo}
		good := 0.138889
		require.NoError(t, svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{BalanceRechargeMultiplier: &good}))
		require.Equal(t, "0.138889", repo.values[SettingBalanceRechargeMult])

		trim := 0.140000
		require.NoError(t, svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{BalanceRechargeMultiplier: &trim}))
		require.Equal(t, "0.14", repo.values[SettingBalanceRechargeMult])

		tooMany := 0.1234567
		err := svc.UpdatePaymentConfig(ctx, UpdatePaymentConfigRequest{BalanceRechargeMultiplier: &tooMany})
		require.Error(t, err)
		require.Equal(t, "INVALID_BALANCE_RECHARGE_MULTIPLIER", infraerrors.Reason(err))
	})
}
