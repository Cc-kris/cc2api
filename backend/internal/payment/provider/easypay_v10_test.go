package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

func TestEasyPayCustomMethodsAndDotsInUpstreamType(t *testing.T) {
	t.Parallel()
	p, err := NewEasyPay("inst-1", map[string]string{
		"pid":           "pid-1",
		"pkey":          "pkey-1",
		"apiBase":       "https://pay.example.com",
		"notifyUrl":     "https://example.com/notify",
		"returnUrl":     "https://example.com/return",
		"paymentMode":   paymentModePopup,
		"customMethods": `[{"type":"usdt_trc20","upstreamType":"usdt.trc20","displayName":"USDT"}]`,
	})
	require.NoError(t, err)
	require.Contains(t, p.SupportedTypes(), payment.PaymentType("usdt_trc20"))

	resp, err := p.CreatePayment(context.Background(), payment.CreatePaymentRequest{
		OrderID:     "sub2-dot-1",
		Amount:      "10.00",
		PaymentType: "usdt_trc20",
		Subject:     "USDT Order",
	})
	require.NoError(t, err)
	parsed, err := url.Parse(resp.PayURL)
	require.NoError(t, err)
	require.Equal(t, "usdt.trc20", parsed.Query().Get("type"))
}

func TestEasyPayRefundSuccessCodeValidationAndBehavior(t *testing.T) {
	t.Parallel()
	_, err := NewEasyPay("inst-bad", map[string]string{
		"pid":               "1001",
		"pkey":              "secret",
		"apiBase":           "https://pay.example.com",
		"notifyUrl":         "https://example.com/notify",
		"returnUrl":         "https://example.com/return",
		"refundSuccessCode": "2",
	})
	require.EqualError(t, err, "easypay refundSuccessCode must be 0 or 1")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok"}`))
	}))
	defer server.Close()

	pZero, err := NewEasyPay("inst-zero", map[string]string{
		"pid":               "1001",
		"pkey":              "secret",
		"apiBase":           server.URL,
		"notifyUrl":         "https://example.com/notify",
		"returnUrl":         "https://example.com/return",
		"refundSuccessCode": "0",
	})
	require.NoError(t, err)
	resp, err := pZero.Refund(context.Background(), payment.RefundRequest{OrderID: "ord1", TradeNo: "t1", Amount: "1.00"})
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusSuccess, resp.Status)

	pOne, err := NewEasyPay("inst-one", map[string]string{
		"pid":       "1001",
		"pkey":      "secret",
		"apiBase":   server.URL,
		"notifyUrl": "https://example.com/notify",
		"returnUrl": "https://example.com/return",
	})
	require.NoError(t, err)
	_, err = pOne.Refund(context.Background(), payment.RefundRequest{OrderID: "ord1", TradeNo: "t1", Amount: "1.00"})
	require.Error(t, err)
}

func TestEasyPayQueryOrderAndConfirmNotification(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		body        string
		wantErr     string
		wantTradeNo string
	}{
		{
			name:        "paid with string status from PHP",
			body:        `{"code":"1","out_trade_no":"sub2_O1","trade_no":"T1","money":"10.00","status":"1"}`,
			wantTradeNo: "T1",
		},
		{
			name:    "failure code overrides paid status",
			body:    `{"code":-1,"msg":"不存在","status":1,"money":"10.00"}`,
			wantErr: "不存在",
		},
		{
			name:    "foreign out_trade_no rejected",
			body:    `{"code":1,"out_trade_no":"sub2_OTHER","status":1,"money":"10.00"}`,
			wantErr: "out_trade_no mismatch",
		},
		{
			name:    "trade_status WAITING overrides status=1",
			body:    `{"code":1,"trade_status":"WAITING","status":1,"money":"10.00"}`,
			wantErr: "not paid",
		},
		{
			name:    "amount mismatch rejected",
			body:    `{"code":1,"status":1,"money":"0.01"}`,
			wantErr: "amount mismatch",
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				require.Equal(t, "order", r.URL.Query().Get("act"))
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			p, err := NewEasyPay("inst", map[string]string{
				"pid":       "1001",
				"pkey":      "secret-key",
				"apiBase":   srv.URL,
				"notifyUrl": "https://example.com/notify",
				"returnUrl": "https://example.com/return",
			})
			require.NoError(t, err)

			n := &payment.PaymentNotification{
				OrderID: "sub2_O1", Amount: 10, Status: payment.NotificationStatusSuccess,
			}
			err = p.ConfirmNotification(context.Background(), n)
			require.Equal(t, int32(1), calls.Load())
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantTradeNo, n.TradeNo)
		})
	}
}

func TestEasyPaySummarizeResponsePreservesUTF8RuneBoundaries(t *testing.T) {
	t.Parallel()
	summary := summarizeEasyPayResponse([]byte(strings.Repeat("错", 171)))
	require.True(t, utf8.ValidString(summary))
	require.True(t, strings.HasSuffix(summary, "..."))
}

func TestEasyPayResolveReturnedRef(t *testing.T) {
	t.Parallel()
	apiBase := "https://pay.example.com/subpath/"

	// Leading slash resolved against apiBase origin preserving query
	require.Equal(t, "https://pay.example.com/pay/qr?id=123&k=v", resolveEasyPayReturnedRef(apiBase, "/pay/qr?id=123&k=v"))
	require.Equal(t, "https://pay.example.com/pay/qr?id=1", resolveEasyPayReturnedRef(apiBase, "  /pay/qr?id=1  "))
	// Absolute URLs, deep links, bare tokens left untouched
	require.Equal(t, "https://cdn.other.com/x?a=1", resolveEasyPayReturnedRef(apiBase, "https://cdn.other.com/x?a=1"))
	require.Equal(t, "alipays://platformapi/startapp?appId=20000067", resolveEasyPayReturnedRef(apiBase, "alipays://platformapi/startapp?appId=20000067"))
	require.Equal(t, "wxp://f2f0abc", resolveEasyPayReturnedRef(apiBase, "wxp://f2f0abc"))
	require.Equal(t, "bare-token-123", resolveEasyPayReturnedRef(apiBase, "bare-token-123"))
	// Protocol-relative //host inherits base scheme
	require.Equal(t, "https://cdn.example.com/p", resolveEasyPayReturnedRef(apiBase, "//cdn.example.com/p"))
}
