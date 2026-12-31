//go:build unit

package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/hook"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type confirmationBalancer struct{ selection payment.InstanceSelection }

func (b *confirmationBalancer) SelectInstance(context.Context, string, payment.PaymentType, payment.Strategy, float64) (*payment.InstanceSelection, error) {
	return &b.selection, nil
}

func (b *confirmationBalancer) GetInstanceConfig(context.Context, int64) (map[string]string, error) {
	return b.selection.Config, nil
}

func newConfirmationService(t *testing.T, base string) (*PaymentService, CreateOrderRequest, *paymentOrderLifecycleRedeemRepo) {
	t.Helper()
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	u, err := client.User.Create().SetEmail("payment@example.test").SetUsername("confirmation").SetPasswordHash("test").Save(ctx)
	require.NoError(t, err)
	inst, err := client.PaymentProviderInstance.Create().SetProviderKey(payment.TypeEasyPay).SetName("local").SetConfig("{}").SetSupportedTypes(payment.TypeAlipay).SetPaymentMode("qrcode").SetEnabled(true).Save(ctx)
	require.NoError(t, err)
	users := &mockUserRepo{getByIDUser: &User{ID: u.ID, Username: u.Username, Email: u.Email, Status: payment.EntityStatusActive}}
	users.updateBalanceFn = func(_ context.Context, _ int64, amount float64) error {
		users.getByIDUser.Balance += amount
		return nil
	}
	codes := &paymentOrderLifecycleRedeemRepo{codesByCode: map[string]*RedeemCode{}}
	settings := &paymentConfigSettingRepoStub{values: map[string]string{
		SettingPaymentEnabled: "true", SettingCustomAmountEnabled: "true", SettingMaxPendingOrders: "1",
	}}
	balancer := &confirmationBalancer{selection: payment.InstanceSelection{
		InstanceID: strconv.FormatInt(inst.ID, 10), ProviderKey: payment.TypeEasyPay,
		PaymentMode: "qrcode", SupportedTypes: payment.TypeAlipay,
		Config: map[string]string{
			"apiBase": base, "pid": "mock", "pkey": "fixture",
			"notifyUrl": "https://example.test/notify", "returnUrl": "https://example.test/return",
		},
	}}
	svc := &PaymentService{
		entClient: client, registry: payment.NewRegistry(), userRepo: users, loadBalancer: balancer,
		configService: NewPaymentConfigService(client, settings, nil),
		redeemService: NewRedeemService(codes, users, nil, nil, nil, client, nil, nil),
	}
	return svc, CreateOrderRequest{
		UserID: u.ID, Amount: 88, PaymentType: payment.TypeAlipay, OrderType: payment.OrderTypeBalance,
		ClientIP: "127.0.0.1", SrcHost: "example.test",
	}, codes
}

func TestEasyPayConfirmationPendingThenVerified(t *testing.T) {
	for _, tc := range []struct{ name, firstQuery string }{
		{"pending", `{"code":1,"status":0}`},
		{"not found", `{"code":-1,"msg":"not found"}`},
		{"invalid response", `{`},
		{"wrong amount", `{"code":1,"status":1,"money":"87.00","trade_no":"wrong"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var creates, queries atomic.Int32
			var merchantRef atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/mapi.php":
					creates.Add(1)
					merchantRef.Store(r.FormValue("out_trade_no"))
					w.WriteHeader(http.StatusBadGateway)
				case "/api.php":
					if r.FormValue("out_trade_no") != merchantRef.Load() {
						t.Error("query changed merchant reference")
					}
					if queries.Add(1) == 1 {
						fmt.Fprint(w, tc.firstQuery)
						return
					}
					fmt.Fprint(w, `{"code":1,"status":1,"money":"88.00","trade_no":"paid-1"}`)
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
			}))
			defer server.Close()
			svc, req, codes := newConfirmationService(t, server.URL)
			resp, err := svc.CreateOrder(ctx, req)
			require.NoError(t, err)
			require.Equal(t, payment.CreatePaymentResultConfirming, resp.ResultType)
			require.Equal(t, OrderStatusPending, resp.Status)
			require.NotEmpty(t, resp.OutTradeNo)
			require.Equal(t, merchantRef.Load(), resp.OutTradeNo)
			require.Empty(t, resp.PayURL)
			require.Empty(t, resp.QRCode)
			require.EqualValues(t, 1, queries.Load())
			order, err := svc.entClient.PaymentOrder.Query().Only(ctx)
			require.NoError(t, err)
			require.Equal(t, resp.OrderID, order.ID)
			require.Equal(t, OrderStatusPending, order.Status)
			require.Empty(t, order.PaymentTradeNo)
			_, err = svc.CreateOrder(ctx, req)
			require.Equal(t, "TOO_MANY_PENDING", infraerrors.Reason(err))
			codes.codesByCode[order.RechargeCode] = &RedeemCode{ID: 1, Code: order.RechargeCode, Type: RedeemTypeBalance, Value: order.Amount, Status: StatusUnused}
			got, err := svc.VerifyOrderByOutTradeNo(ctx, resp.OutTradeNo, req.UserID)
			require.NoError(t, err)
			require.Equal(t, OrderStatusCompleted, got.Status)
			require.Equal(t, "paid-1", got.PaymentTradeNo)
			require.Len(t, codes.useCalls, 1)
			require.EqualValues(t, 1, creates.Load())
			require.EqualValues(t, 2, queries.Load())
		})
	}
}

func TestEasyPayConfirmationCancelAndCallback(t *testing.T) {
	for _, tc := range []struct {
		name, query           string
		callback              bool
		wantStatus, wantTrade string
	}{
		{"amount mismatch", `{"code":1,"status":1,"money":"89.00","trade_no":"wrong"}`, false, OrderStatusPending, "original"},
		{"paid query", `{"code":1,"status":1,"money":"88.00","trade_no":"verified"}`, false, OrderStatusCompleted, "verified"},
		{"delayed paid query", `{"code":1,"status":1,"money":"88.00","trade_no":"stale"}`, true, OrderStatusCompleted, "callback"},
		{"delayed unpaid query", `{"code":1,"status":0}`, true, OrderStatusCompleted, "callback"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			arrived := make(chan struct{}, 1)
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mapi.php" {
					fmt.Fprint(w, `{"code":1,"trade_no":"original","payurl":"/pay"}`)
					return
				}
				if tc.callback {
					arrived <- struct{}{}
					<-release
				}
				fmt.Fprint(w, tc.query)
			}))
			defer server.Close()
			svc, req, codes := newConfirmationService(t, server.URL)
			resp, err := svc.CreateOrder(ctx, req)
			require.NoError(t, err)
			order, err := svc.entClient.PaymentOrder.Get(ctx, resp.OrderID)
			require.NoError(t, err)
			require.Equal(t, "original", order.PaymentTradeNo)
			codes.codesByCode[order.RechargeCode] = &RedeemCode{ID: 1, Code: order.RechargeCode, Type: RedeemTypeBalance, Value: order.Amount, Status: StatusUnused}
			type cancelResult struct {
				message string
				err     error
			}
			done := make(chan cancelResult, 1)
			go func() { msg, err := svc.CancelOrder(ctx, order.ID, req.UserID); done <- cancelResult{msg, err} }()
			if tc.callback {
				select {
				case <-arrived:
					err = svc.HandlePaymentNotification(ctx, &payment.PaymentNotification{OrderID: order.OutTradeNo, Status: payment.NotificationStatusSuccess, Amount: 88, TradeNo: "callback", Metadata: map[string]string{"pid": "mock"}}, payment.TypeEasyPay)
					close(release)
					require.NoError(t, err)
				case <-time.After(5 * time.Second):
					close(release)
					t.Fatal("cancel did not query gateway")
				}
			}
			result := <-done
			require.NoError(t, result.err)
			require.Equal(t, checkPaidResultAlreadyPaid, result.message)
			got, err := svc.entClient.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, tc.wantStatus, got.Status)
			require.Equal(t, tc.wantTrade, got.PaymentTradeNo)
			if tc.wantStatus == OrderStatusCompleted {
				require.Len(t, codes.useCalls, 1)
			} else {
				require.Empty(t, codes.useCalls)
				require.Nil(t, got.PaidAt)
			}
		})
	}
}

func TestEasyPayConfirmationCancelDialBackoff(t *testing.T) {
	// A closed loopback listener fails before any request can be sent.
	offline := httptest.NewServer(http.NotFoundHandler())
	offline.Close()
	svc, req, _ := newConfirmationService(t, offline.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var failures atomic.Int32
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{ConnectDone: func(_, _ string, err error) {
		if err != nil {
			failures.Add(1)
			time.AfterFunc(50*time.Millisecond, cancel)
		}
	}})
	_, err := svc.CreateOrder(ctx, req)
	require.Error(t, err)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.EqualValues(t, 1, failures.Load())
	order, err := svc.entClient.PaymentOrder.Query().Only(context.Background())
	require.NoError(t, err)
	require.Equal(t, OrderStatusFailed, order.Status)
	// With max pending set to one, a leaked PENDING would block this retry.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"code":1,"payurl":"/pay"}`) }))
	defer server.Close()
	svc.loadBalancer.(*confirmationBalancer).selection.Config["apiBase"] = server.URL
	resp, err := svc.CreateOrder(context.Background(), req)
	require.NoError(t, err)
	require.NotEqual(t, order.ID, resp.OrderID)
	require.NotEmpty(t, resp.PayURL)
}

func TestEasyPayConfirmationFailureWriteError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"code":-1,"msg":"rejected"}`)
	}))
	defer server.Close()
	svc, req, _ := newConfirmationService(t, server.URL)
	svc.entClient.PaymentOrder.Use(func(next dbent.Mutator) dbent.Mutator {
		return hook.PaymentOrderFunc(func(ctx context.Context, m *dbent.PaymentOrderMutation) (dbent.Value, error) {
			if status, ok := m.Status(); ok && status == OrderStatusFailed {
				deadline, bounded := ctx.Deadline()
				require.True(t, bounded)
				require.Positive(t, time.Until(deadline))
				require.LessOrEqual(t, time.Until(deadline), 5*time.Second)
				return nil, fmt.Errorf("simulated status write error")
			}
			return next.Mutate(ctx, m)
		})
	})
	resp, err := svc.CreateOrder(context.Background(), req)
	require.Nil(t, resp)
	require.Equal(t, "ORDER_STATUS_UPDATE_FAILED", infraerrors.Reason(err))
	order, err := svc.entClient.PaymentOrder.Query().Only(context.Background())
	require.NoError(t, err)
	require.Equal(t, OrderStatusPending, order.Status)
}
