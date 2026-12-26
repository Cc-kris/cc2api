package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/require"
)

func TestSanitizeAdminPaymentOrderForResponseWhitelistDTO(t *testing.T) {
	now := time.Now()
	fxVerID := int64(77)
	fxRate := decimal.RequireFromString("0.14")
	order := &dbent.PaymentOrder{
		ID:              1,
		UserID:          2,
		Amount:          120,
		PayAmount:       100,
		FeeRate:         0,
		BonusAmount:     20,
		FxRateVersionID: &fxVerID,
		FxRateToUsd:     &fxRate,
		OutTradeNo:      "sub2_202606250001",
		PaymentType:     "alipay",
		OrderType:       "balance",
		Status:          "COMPLETED",
		ExpiresAt:       now,
		CreatedAt:       now,
		UpdatedAt:       now,
		ProviderSnapshot: map[string]any{
			"schema_version": 2,
			"currency":       "CNY",
			"secret_hint":    "must-not-leak",
		},
	}

	got := sanitizeAdminPaymentOrderForResponse(order)
	require.NotNil(t, got)
	require.Equal(t, "CNY", got.Currency)
	require.InDelta(t, 20.0, got.BonusAmount, 1e-8)
	require.NotNil(t, got.FxRateVersionID)
	require.Equal(t, int64(77), *got.FxRateVersionID)
	require.NotNil(t, got.FxRateToUSD)
	require.True(t, got.FxRateToUSD.Equal(fxRate))

	body, err := json.Marshal(got)
	require.NoError(t, err)
	require.False(t, strings.Contains(string(body), "provider_snapshot"), "provider_snapshot must never leak: %s", string(body))
	require.False(t, strings.Contains(string(body), "must-not-leak"))
}

type previewFXLookupStub struct {
	service.FinancePriceLookupRepository
	fx *service.FinanceFXRateVersion
}

func (s *previewFXLookupStub) FindFinanceFXRateAt(context.Context, string, time.Time) (*service.FinanceFXRateVersion, error) {
	return s.fx, nil
}

type previewSettingRepoStub struct {
	values map[string]string
}

func (s *previewSettingRepoStub) Get(context.Context, string) (*service.Setting, error) {
	return nil, service.ErrSettingNotFound
}
func (s *previewSettingRepoStub) GetValue(_ context.Context, k string) (string, error) {
	if v, ok := s.values[k]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}
func (s *previewSettingRepoStub) Set(context.Context, string, string) error { return nil }
func (s *previewSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = s.values[k]
	}
	return out, nil
}
func (s *previewSettingRepoStub) SetMultiple(context.Context, map[string]string) error { return nil }
func (s *previewSettingRepoStub) GetAll(context.Context) (map[string]string, error) {
	return s.values, nil
}
func (s *previewSettingRepoStub) Delete(context.Context, string) error { return nil }

func TestAdminPaymentHandler_PreviewSubscriptionCNY(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfgSvc := service.NewPaymentConfigService(nil, &previewSettingRepoStub{values: map[string]string{
		service.SettingSubscriptionCNYConversionEnabled: "true",
		service.SettingRechargeFeeRate:                  "0",
	}}, nil)
	paySvc := service.NewPaymentService(nil, nil, nil, nil, nil, cfgSvc, nil, nil, nil)
	paySvc.SetFinancePriceSelector(service.NewFinancePriceSelector(&previewFXLookupStub{
		fx: &service.FinanceFXRateVersion{ID: 8, Currency: "CNY", RateToUSD: "0.14"},
	}))

	h := NewPaymentHandler(paySvc, cfgSvc)
	r := gin.New()
	r.GET("/api/v1/admin/payment/subscription-cny-preview", h.PreviewSubscriptionCNY)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/payment/subscription-cny-preview?price_usd=14", nil)
	r.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var resp struct {
		Code int                                     `json:"code"`
		Data *service.SubscriptionCNYPreviewResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
	require.Equal(t, 0, resp.Code)
	require.NotNil(t, resp.Data)
	require.True(t, resp.Data.Enabled)
	require.True(t, resp.Data.RateAvailable)
	require.InDelta(t, 100.0, resp.Data.CNYBase, 1e-8)
	require.InDelta(t, 100.0, resp.Data.CNYTotal, 1e-8)

	// Invalid negative price -> 400
	recBad := httptest.NewRecorder()
	reqBad := httptest.NewRequest(http.MethodGet, "/api/v1/admin/payment/subscription-cny-preview?price_usd=-5", nil)
	r.ServeHTTP(recBad, reqBad)
	require.Equal(t, http.StatusBadRequest, recBad.Code)
}
