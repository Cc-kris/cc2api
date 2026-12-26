//go:build unit

package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type stubFXLookupRepo struct {
	FinancePriceLookupRepository
	fx  *FinanceFXRateVersion
	err error
}

func (r *stubFXLookupRepo) FindFinanceFXRateAt(context.Context, string, time.Time) (*FinanceFXRateVersion, error) {
	return r.fx, r.err
}

func TestValidateOrderInput_RejectsSubscriptionWhenDisabled(t *testing.T) {
	t.Parallel()
	svc := &PaymentService{}
	_, err := svc.validateOrderInput(context.Background(), CreateOrderRequest{
		OrderType:   payment.OrderTypeSubscription,
		PaymentType: payment.TypeAlipay,
		PlanID:      1,
	}, &PaymentConfig{
		Enabled:             true,
		SubscriptionEnabled: false,
	})
	require.Error(t, err)
	require.Equal(t, 403, infraerrors.Code(err))
	require.Equal(t, "SUBSCRIPTION_DISABLED", infraerrors.Reason(err))
}

func TestSubscriptionCNYConversion_FinanceFXAndPreview(t *testing.T) {
	ctx := context.Background()
	selector := NewFinancePriceSelector(&stubFXLookupRepo{
		fx: &FinanceFXRateVersion{
			ID:        42,
			Currency:  "CNY",
			RateToUSD: "0.14",
		},
	})
	settingRepo := &paymentConfigSettingRepoStub{values: map[string]string{
		SettingPaymentEnabled:                   "true",
		SettingSubscriptionCNYConversionEnabled: "true",
		SettingRechargeFeeRate:                  "2",
	}}
	cfgSvc := &PaymentConfigService{settingRepo: settingRepo}
	svc := &PaymentService{
		configService:        cfgSvc,
		financePriceSelector: selector,
	}

	// 14 USD / 0.14 = 100.00 CNY; + 2% fee = 102.00 CNY
	preview, err := svc.PreviewSubscriptionCNY(ctx, 14)
	require.NoError(t, err)
	require.True(t, preview.Enabled)
	require.True(t, preview.RateAvailable)
	require.NotNil(t, preview.FXRateVersionID)
	require.Equal(t, int64(42), *preview.FXRateVersionID)
	require.Equal(t, "0.14", preview.FXRateToUSD)
	require.InDelta(t, 100.0, preview.CNYBase, 1e-8)
	require.InDelta(t, 102.0, preview.CNYTotal, 1e-8)

	// Order calculation resolves FX version + rate and computes CNY pay amount
	_, payAmt, fxVerID, fxRate, err := svc.calculateCreateOrderPayAmountForOrderType(ctx, 14, 2, "CNY", payment.OrderTypeSubscription, &PaymentConfig{SubscriptionCNYConversionEnabled: true}, time.Now().UTC())
	require.NoError(t, err)
	require.InDelta(t, 102.0, payAmt, 1e-8)
	require.NotNil(t, fxVerID)
	require.Equal(t, int64(42), *fxVerID)
	require.NotNil(t, fxRate)
	require.Equal(t, "0.14", fxRate.String())

	// Missing Finance FX rate -> 409 FX_RATE_UNAVAILABLE
	svcNoFX := &PaymentService{
		configService:        cfgSvc,
		financePriceSelector: NewFinancePriceSelector(&stubFXLookupRepo{fx: nil}),
	}
	_, _, _, _, err = svcNoFX.calculateCreateOrderPayAmountForOrderType(ctx, 14, 2, "CNY", payment.OrderTypeSubscription, &PaymentConfig{SubscriptionCNYConversionEnabled: true}, time.Now().UTC())
	require.Error(t, err)
	require.Equal(t, 409, infraerrors.Code(err))
	require.Equal(t, "FX_RATE_UNAVAILABLE", infraerrors.Reason(err))

	// Preview when FX unavailable reports RateAvailable=false without error
	previewMissing, err := svcNoFX.PreviewSubscriptionCNY(ctx, 14)
	require.NoError(t, err)
	require.True(t, previewMissing.Enabled)
	require.False(t, previewMissing.RateAvailable)
}

func TestSanitizeCreatePaymentResponseDetailsRemovesNULBytes(t *testing.T) {
	t.Parallel()
	resp := &payment.CreatePaymentResponse{
		TradeNo:      "trade\x00-no",
		PayURL:       "https://pay.example.com/\x00checkout",
		QRCode:       "wxp://payment-token\x00",
		ClientSecret: "secret\x00unchanged",
	}
	sanitizeCreatePaymentResponseDetails(resp)
	require.False(t, strings.ContainsRune(resp.TradeNo, 0))
	require.False(t, strings.ContainsRune(resp.PayURL, 0))
	require.False(t, strings.ContainsRune(resp.QRCode, 0))
	require.Equal(t, "trade-no", resp.TradeNo)
	require.Equal(t, "https://pay.example.com/checkout", resp.PayURL)
	require.Equal(t, "wxp://payment-token", resp.QRCode)
	require.Equal(t, "secret\x00unchanged", resp.ClientSecret)
}

func TestPsComputeValidityDays_SupportsPluralWeekAndMonth(t *testing.T) {
	t.Parallel()
	require.Equal(t, 14, psComputeValidityDays(2, "week"))
	require.Equal(t, 14, psComputeValidityDays(2, "weeks"))
	require.Equal(t, 60, psComputeValidityDays(2, "month"))
	require.Equal(t, 60, psComputeValidityDays(2, "months"))
	require.Equal(t, 10, psComputeValidityDays(10, "day"))
}

func TestShouldUseAlipayMobilePrecreate(t *testing.T) {
	t.Parallel()
	cfg := &PaymentConfig{AlipayMobilePrecreateDeepLink: true}
	alipaySel := &payment.InstanceSelection{ProviderKey: payment.TypeAlipay}
	easypaySel := &payment.InstanceSelection{ProviderKey: payment.TypeEasyPay}
	require.True(t, shouldUseAlipayMobilePrecreate(CreateOrderRequest{IsMobile: true}, cfg, alipaySel))
	require.False(t, shouldUseAlipayMobilePrecreate(CreateOrderRequest{IsMobile: false}, cfg, alipaySel))
	require.False(t, shouldUseAlipayMobilePrecreate(CreateOrderRequest{IsMobile: true}, cfg, easypaySel))
	require.False(t, shouldUseAlipayMobilePrecreate(CreateOrderRequest{IsMobile: true}, &PaymentConfig{AlipayMobilePrecreateDeepLink: false}, alipaySel))
}
