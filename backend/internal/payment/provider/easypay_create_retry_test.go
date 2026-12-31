package provider

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync/atomic"
	"testing"
	"testing/iotest"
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

func TestEasyPayCreateOrderRetriesOnlyBeforeSend(t *testing.T) {
	p := newTestEasyPay(t, "https://pay.example.com")
	var calls atomic.Int32
	p.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		if n <= 2 {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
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
	require.NotErrorIs(t, err, ErrEasyPayCreateUnknown)
	require.Equal(t, int32(1), calls.Load(), "business errors must not be retried")
}

func TestEasyPayCreateOrderAmbiguousNeverReplayed(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"timeout", ""}, {"connected then dial error", ""}, {"read error", ""}, {"redirect", ""}, {"502", `{"code":-1,"msg":"upstream"}`},
		{"invalid JSON", `{"code":`}, {"missing code", `{}`}, {"missing payment details", `{"code":1}`},
		{"duplicate", `{"code":-1,"msg":"商户订单号已存在"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newTestEasyPay(t, "https://pay.example.com")
			calls := 0
			p.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				require.NoError(t, req.ParseForm())
				require.Equal(t, "original", req.PostForm.Get("out_trade_no"))
				resp := jsonResp(req, tc.body)
				switch tc.name {
				case "timeout":
					return nil, context.DeadlineExceeded
				case "connected then dial error":
					httptrace.ContextClientTrace(req.Context()).GotConn(httptrace.GotConnInfo{})
					return nil, &net.OpError{Op: "dial", Err: io.EOF}
				case "read error":
					resp.Body = io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))
				case "redirect":
					resp.StatusCode = http.StatusTemporaryRedirect
					resp.Header.Set("Location", "/replay")
				case "502":
					resp.StatusCode = http.StatusBadGateway
				}
				return resp, nil
			})}
			_, err := p.CreatePayment(context.Background(), payment.CreatePaymentRequest{OrderID: "original", Amount: "10.00", PaymentType: payment.TypeAlipay})
			require.ErrorIs(t, err, ErrEasyPayCreateUnknown)
			require.Equal(t, 1, calls)
		})
	}
}

func TestEasyPayRequestDeadlines(t *testing.T) {
	for _, parent := range []time.Duration{0, 2 * time.Minute, 2 * time.Second} {
		t.Run(parent.String(), func(t *testing.T) {
			ctx := context.Background()
			if parent > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, parent)
				defer cancel()
			}
			p := newTestEasyPay(t, "https://pay.example.com")
			calls := 0
			p.httpClient = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				want := 10 * time.Second
				if req.URL.Path == "/mapi.php" {
					want = 60 * time.Second
				}
				deadline, ok := req.Context().Deadline()
				require.True(t, ok)
				if parent > 0 && parent < want {
					d, _ := ctx.Deadline()
					require.Equal(t, d, deadline)
				} else {
					require.WithinDuration(t, time.Now().Add(want), deadline, time.Second)
				}
				return jsonResp(req, `{"code":1,"payurl":"/pay","status":0}`), nil
			})}
			_, err := p.CreatePayment(ctx, payment.CreatePaymentRequest{OrderID: "order", Amount: "10.00", PaymentType: payment.TypeAlipay})
			require.NoError(t, err)
			_, err = p.QueryOrder(ctx, "order")
			require.NoError(t, err)
			_, err = p.Refund(ctx, payment.RefundRequest{OrderID: "order", Amount: "1.00"})
			require.NoError(t, err)
			_, err = p.get(ctx, "https://pay.example.com/api.php", nil)
			require.NoError(t, err)
			require.Equal(t, 4, calls)
		})
	}
}
