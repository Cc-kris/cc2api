//go:build unit

package service

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/stretchr/testify/require"
)

type refundBonusTestProvider struct {
	refundResp *payment.RefundResponse
	refundErr  error
}

func (p refundBonusTestProvider) Name() string        { return "alipay" }
func (p refundBonusTestProvider) ProviderKey() string { return payment.TypeAlipay }
func (p refundBonusTestProvider) SupportedTypes() []payment.PaymentType {
	return []payment.PaymentType{payment.TypeAlipay}
}
func (p refundBonusTestProvider) CreatePayment(context.Context, payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	panic("unexpected")
}
func (p refundBonusTestProvider) QueryOrder(context.Context, string) (*payment.QueryOrderResponse, error) {
	panic("unexpected")
}
func (p refundBonusTestProvider) VerifyNotification(context.Context, string, map[string]string) (*payment.PaymentNotification, error) {
	panic("unexpected")
}
func (p refundBonusTestProvider) Refund(context.Context, payment.RefundRequest) (*payment.RefundResponse, error) {
	return p.refundResp, p.refundErr
}

func TestExecuteRefund_ClawsBackPromotionCreditAndRollsBackOnGatewayFail(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	ensurePaymentAuditOrderActionUniqueIndex(t, ctx, client)

	inst, err := client.PaymentProviderInstance.Create().
		SetProviderKey(payment.TypeAlipay).
		SetName("Alipay Refund").
		SetConfig(`{}`).
		SetSupportedTypes("alipay").
		SetRefundEnabled(true).
		SetEnabled(true).
		Save(ctx)
	require.NoError(t, err)

	makeOrder := func(tag string) int64 {
		user, uErr := client.User.Create().
			SetEmail("refund-bonus-" + tag + "@example.com").
			SetPasswordHash("hash").
			SetUsername("rb-" + tag).
			Save(ctx)
		require.NoError(t, uErr)
		instID := strconv.FormatInt(inst.ID, 10)
		o, oErr := client.PaymentOrder.Create().
			SetUserID(user.ID).
			SetUserEmail(user.Email).
			SetUserName(user.Username).
			SetAmount(120).
			SetPayAmount(100).
			SetBonusAmount(20).
			SetFeeRate(0).
			SetRechargeCode("PAY-RB-" + tag).
			SetOutTradeNo("sub2_rb_" + tag).
			SetPaymentType(payment.TypeAlipay).
			SetPaymentTradeNo("trade-rb-" + tag).
			SetOrderType(payment.OrderTypeBalance).
			SetProviderInstanceID(instID).
			SetStatus(OrderStatusCompleted).
			SetExpiresAt(time.Now().Add(time.Hour)).
			SetClientIP("127.0.0.1").
			SetSrcHost("api.example.com").
			Save(ctx)
		require.NoError(t, oErr)
		return o.ID
	}

	t.Run("success claws back min(remaining, bonus_amount) and writes audit", func(t *testing.T) {
		oid := makeOrder("ok")
		order, err := client.PaymentOrder.Get(ctx, oid)
		require.NoError(t, err)

		restore := SetPaymentProviderFactoryForTest(func(string, string, map[string]string) (payment.Provider, error) {
			return refundBonusTestProvider{refundResp: &payment.RefundResponse{Status: payment.ProviderStatusSuccess}}, nil
		})
		defer restore()

		userRepo := &mockUserRepo{
			getByIDUser: &User{ID: order.UserID, Balance: 150},
			deductAvailableBalanceFn: func(_ context.Context, _ int64, amt float64) (float64, error) {
				return amt, nil
			},
		}
		promoRepo := &paymentFulfillmentPromoCreditStub{clawbackAmt: 12.5}
		cfgSvc := &PaymentConfigService{entClient: client}
		svc := &PaymentService{
			entClient:           client,
			loadBalancer:        payment.NewDefaultLoadBalancer(client, nil),
			configService:       cfgSvc,
			userRepo:            userRepo,
			promotionCreditRepo: promoRepo,
		}

		plan, early, err := svc.PrepareRefund(ctx, oid, 120, "test refund", false, true)
		require.NoError(t, err)
		require.Nil(t, early)
		require.InDelta(t, 20.0, plan.PromotionCreditToClawback, 1e-8)

		res, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.True(t, res.Success)
		require.Len(t, promoRepo.clawbackCalls, 1)
		require.InDelta(t, 20.0, promoRepo.clawbackCalls[0].amount, 1e-8)
		require.Empty(t, promoRepo.grantCalls)

		audit, err := client.PaymentAuditLog.Query().
			Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(oid, 10)), paymentauditlog.ActionEQ("RECHARGE_BONUS_CLAWED_BACK")).
			Only(ctx)
		require.NoError(t, err)
		require.Contains(t, audit.Detail, `"clawedBackAmount":12.5`)
	})

	t.Run("gateway failure restores clawed-back promotion credit", func(t *testing.T) {
		oid := makeOrder("gwfail")
		order, err := client.PaymentOrder.Get(ctx, oid)
		require.NoError(t, err)

		restore := SetPaymentProviderFactoryForTest(func(string, string, map[string]string) (payment.Provider, error) {
			return refundBonusTestProvider{refundErr: errors.New("gateway timeout")}, nil
		})
		defer restore()

		restoredBalance := 0.0
		userRepo := &mockUserRepo{
			getByIDUser: &User{ID: order.UserID, Balance: 150},
			deductAvailableBalanceFn: func(_ context.Context, _ int64, amt float64) (float64, error) {
				return amt, nil
			},
			updateBalanceFn: func(_ context.Context, _ int64, amt float64) error {
				restoredBalance += amt
				return nil
			},
		}
		promoRepo := &paymentFulfillmentPromoCreditStub{clawbackAmt: 15}
		cfgSvc := &PaymentConfigService{entClient: client}
		svc := &PaymentService{
			entClient:           client,
			loadBalancer:        payment.NewDefaultLoadBalancer(client, nil),
			configService:       cfgSvc,
			userRepo:            userRepo,
			promotionCreditRepo: promoRepo,
		}

		plan, early, err := svc.PrepareRefund(ctx, oid, 120, "test fail", false, true)
		require.NoError(t, err)
		require.Nil(t, early)

		res, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.False(t, res.Success)
		require.InDelta(t, 120.0, restoredBalance, 1e-8)
		require.Len(t, promoRepo.clawbackCalls, 1)
		require.Len(t, promoRepo.grantCalls, 1, "promotion credit must be restored when gateway refund fails")
		require.InDelta(t, 15.0, promoRepo.grantCalls[0].amount, 1e-8)
	})
}
