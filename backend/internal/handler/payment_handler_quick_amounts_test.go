package handler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/enttest"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"
)

type paymentHandlerSettingRepoStub struct {
	values map[string]string
}

func (s *paymentHandlerSettingRepoStub) Get(context.Context, string) (*service.Setting, error) {
	return nil, service.ErrSettingNotFound
}
func (s *paymentHandlerSettingRepoStub) GetValue(_ context.Context, key string) (string, error) {
	return s.values[key], nil
}
func (s *paymentHandlerSettingRepoStub) Set(context.Context, string, string) error { return nil }
func (s *paymentHandlerSettingRepoStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = s.values[k]
	}
	return out, nil
}
func (s *paymentHandlerSettingRepoStub) SetMultiple(_ context.Context, values map[string]string) error {
	if s.values == nil {
		s.values = map[string]string{}
	}
	for k, v := range values {
		s.values[k] = v
	}
	return nil
}
func (s *paymentHandlerSettingRepoStub) GetAll(context.Context) (map[string]string, error) {
	return s.values, nil
}
func (s *paymentHandlerSettingRepoStub) Delete(context.Context, string) error { return nil }

func newPaymentHandlerQuickAmountsTestClient(t *testing.T) *dbent.Client {
	t.Helper()
	dbName := fmt.Sprintf(
		"file:%s?mode=memory&cache=shared",
		strings.NewReplacer("/", "_", " ", "_").Replace(t.Name()),
	)
	db, err := sql.Open("sqlite", dbName)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.Exec("PRAGMA foreign_keys = ON")
	require.NoError(t, err)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func TestPaymentHandlerGetCheckoutInfoQuickAmountsAndCustomSwitch(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("default config returns [10,50,100,500] and custom_amount_enabled=false", func(t *testing.T) {
		client := newPaymentHandlerQuickAmountsTestClient(t)
		repo := &paymentHandlerSettingRepoStub{values: map[string]string{
			service.SettingPaymentEnabled: "true",
		}}
		cfgSvc := service.NewPaymentConfigService(client, repo, nil)
		h := NewPaymentHandler(nil, cfgSvc)

		r := gin.New()
		r.GET("/api/v1/payment/checkout-info", h.GetCheckoutInfo)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/payment/checkout-info", nil)
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp struct {
			Code int                  `json:"code"`
			Data checkoutInfoResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.Equal(t, []float64{10, 50, 100, 500}, resp.Data.QuickAmounts)
		require.False(t, resp.Data.CustomAmountEnabled)
	})

	t.Run("configured quick amounts and custom_amount_enabled=true", func(t *testing.T) {
		client := newPaymentHandlerQuickAmountsTestClient(t)
		repo := &paymentHandlerSettingRepoStub{values: map[string]string{
			service.SettingPaymentEnabled:      "true",
			service.SettingQuickAmounts:        "[20,88.5,200]",
			service.SettingCustomAmountEnabled: "true",
		}}
		cfgSvc := service.NewPaymentConfigService(client, repo, nil)
		h := NewPaymentHandler(nil, cfgSvc)

		r := gin.New()
		r.GET("/api/v1/payment/checkout-info", h.GetCheckoutInfo)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/payment/checkout-info", nil)
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)

		var resp struct {
			Code int                  `json:"code"`
			Data checkoutInfoResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp))
		require.Equal(t, 0, resp.Code)
		require.Equal(t, []float64{20, 88.5, 200}, resp.Data.QuickAmounts)
		require.True(t, resp.Data.CustomAmountEnabled)
	})

	t.Run("empty quick amounts serializes as [] not null", func(t *testing.T) {
		client := newPaymentHandlerQuickAmountsTestClient(t)
		repo := &paymentHandlerSettingRepoStub{values: map[string]string{
			service.SettingPaymentEnabled:      "true",
			service.SettingQuickAmounts:        "[]",
			service.SettingCustomAmountEnabled: "true",
		}}
		cfgSvc := service.NewPaymentConfigService(client, repo, nil)
		h := NewPaymentHandler(nil, cfgSvc)

		r := gin.New()
		r.GET("/api/v1/payment/checkout-info", h.GetCheckoutInfo)

		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/payment/checkout-info", nil)
		r.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code)
		require.Contains(t, rec.Body.String(), `"quick_amounts":[]`)
		require.Contains(t, rec.Body.String(), `"custom_amount_enabled":true`)
	})
}

func TestPaymentHandlerCreateOrderRejectsCustomAmountWhenDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)

	client := newPaymentHandlerQuickAmountsTestClient(t)
	repo := &paymentHandlerSettingRepoStub{values: map[string]string{
		service.SettingPaymentEnabled:      "true",
		service.SettingQuickAmounts:        "[10,50,100]",
		service.SettingCustomAmountEnabled: "false",
	}}
	cfgSvc := service.NewPaymentConfigService(client, repo, nil)
	paySvc := service.NewPaymentService(client, nil, nil, nil, nil, cfgSvc, nil, nil, nil)
	h := NewPaymentHandler(paySvc, cfgSvc)

	r := gin.New()
	r.POST("/api/v1/payment/orders", func(c *gin.Context) {
		c.Set(string(middleware2.ContextKeyUser), middleware2.AuthSubject{UserID: 42, Concurrency: 1})
		h.CreateOrder(c)
	})

	body, err := json.Marshal(map[string]any{
		"amount":       25,
		"payment_type": payment.TypeAlipay,
		"order_type":   payment.OrderTypeBalance,
	})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/payment/orders", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusBadRequest, rec.Code)
	require.Contains(t, rec.Body.String(), "CUSTOM_AMOUNT_DISABLED")

	count, countErr := client.PaymentOrder.Query().Count(context.Background())
	require.NoError(t, countErr)
	require.Equal(t, 0, count)
}
