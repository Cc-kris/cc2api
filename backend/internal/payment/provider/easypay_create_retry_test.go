package provider

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func jsonResp(req *http.Request, body string) *http.Response {
	rec := httptest.NewRecorder()
	rec.Header().Set("Content-Type", "application/json")
	_, _ = rec.Write([]byte(body))
	resp := rec.Result()
	resp.Request = req
	return resp
}

func TestEasyPayCreateOrderRetriesTransientNetworkErrors(t *testing.T) {
	p := newTestEasyPay(t, "https://pay.example.com")
	var calls atomic.Int32
	p.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		if n <= 2 {
			return nil, errors.New("simulated timeout")
		}
		return jsonResp(req, `{"code":1,"trade_no":"t-1","payurl":"https://pay.example.com/qr"}`), nil
	})}

	start := time.Now()
	resp, err := p.CreatePayment(context.Background(), payment.CreatePaymentRequest{
		OrderID:     "order-retry-1",
		Amount:      "10.00",
		PaymentType: "alipay",
		Subject:     "Retry Test",
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.Equal(t, int32(3), calls.Load(), "expected 2 failures + 1 success")
	require.Less(t, time.Since(start), 10*time.Second)
}

func TestEasyPayCreateOrderDoesNotRetryGatewayBusinessError(t *testing.T) {
	p := newTestEasyPay(t, "https://pay.example.com")
	var calls atomic.Int32
	p.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		return jsonResp(req, `{"code":-1,"msg":"商户不存在"}`), nil
	})}

	_, err := p.CreatePayment(context.Background(), payment.CreatePaymentRequest{
		OrderID:     "order-biz-1",
		Amount:      "10.00",
		PaymentType: "alipay",
		Subject:     "Biz Error",
	})
	require.Error(t, err)
	require.Equal(t, int32(1), calls.Load(), "business errors must not be retried")
}
