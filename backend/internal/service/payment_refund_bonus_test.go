//go:build unit

package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/ent/paymentauditlog"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	"github.com/shopspring/decimal"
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

type refundBonusQueryTestProvider struct {
	refundBonusTestProvider
	queryResp *payment.RefundResponse
	queryErr  error
}

func (p refundBonusQueryTestProvider) QueryRefund(context.Context, payment.RefundQueryRequest) (*payment.RefundResponse, error) {
	return p.queryResp, p.queryErr
}

type promoCreditCall struct {
	userID int64
	amount float64
}

type statefulPromoCreditRepoStub struct {
	remaining     decimal.Decimal
	clawbackCalls []promoCreditCall
	grantCalls    []promoCreditCall
}

func (s *statefulPromoCreditRepoStub) GrantPromotionCredit(_ context.Context, userID int64, amount float64) error {
	s.grantCalls = append(s.grantCalls, promoCreditCall{userID: userID, amount: amount})
	s.remaining = s.remaining.Add(decimal.NewFromFloat(amount).Round(10)).Round(10)
	return nil
}

func (s *statefulPromoCreditRepoStub) ClawbackPromotionCredit(_ context.Context, userID int64, amount float64) (float64, error) {
	s.clawbackCalls = append(s.clawbackCalls, promoCreditCall{userID: userID, amount: amount})
	requested := decimal.NewFromFloat(amount).Round(10)
	deducted := requested
	if s.remaining.LessThan(deducted) {
		deducted = s.remaining
	}
	s.remaining = s.remaining.Sub(deducted).Round(10)
	return deducted.Round(10).InexactFloat64(), nil
}

func TestExecuteRefund_PreservesSubCentPromotionCreditPrecision(t *testing.T) {
	ctx := context.Background()
	client := newPaymentConfigServiceTestClient(t)
	ensurePaymentAuditOrderActionUniqueIndex(t, ctx, client)

	inst, err := client.PaymentProviderInstance.Create().
		SetProviderKey(payment.TypeAlipay).
		SetName("Alipay SubCent Refund").
		SetConfig(`{}`).
		SetSupportedTypes("alipay").
		SetRefundEnabled(true).
		SetEnabled(true).
		Save(ctx)
	require.NoError(t, err)

	makeOrder := func(tag string) int64 {
		user, uErr := client.User.Create().
			SetEmail("refund-subcent-" + tag + "@example.com").
			SetPasswordHash("hash").
			SetUsername("rsc-" + tag).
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
			SetRechargeCode("PAY-RSC-" + tag).
			SetOutTradeNo("sub2_rsc_" + tag).
			SetPaymentType(payment.TypeAlipay).
			SetPaymentTradeNo("trade-rsc-" + tag).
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

	t.Run("success records exact 0.005 in audit logs", func(t *testing.T) {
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
		promoRepo := &statefulPromoCreditRepoStub{remaining: decimal.RequireFromString("0.005")}
		svc := &PaymentService{
			entClient:           client,
			loadBalancer:        payment.NewDefaultLoadBalancer(client, nil),
			configService:       &PaymentConfigService{entClient: client},
			userRepo:            userRepo,
			promotionCreditRepo: promoRepo,
		}

		plan, early, err := svc.PrepareRefund(ctx, oid, 120, "sub-cent refund", false, true)
		require.NoError(t, err)
		require.Nil(t, early)

		res, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.True(t, res.Success)
		require.Equal(t, 0.005, plan.PromotionCreditToClawback)
		require.True(t, promoRepo.remaining.IsZero())
		require.Empty(t, promoRepo.grantCalls)

		clawAudit, err := client.PaymentAuditLog.Query().
			Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(oid, 10)), paymentauditlog.ActionEQ("RECHARGE_BONUS_CLAWED_BACK")).
			Only(ctx)
		require.NoError(t, err)
		var clawPayload map[string]float64
		require.NoError(t, json.Unmarshal([]byte(clawAudit.Detail), &clawPayload))
		require.Equal(t, 0.005, clawPayload["clawedBackAmount"])

		successAudit, err := client.PaymentAuditLog.Query().
			Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(oid, 10)), paymentauditlog.ActionEQ("REFUND_SUCCESS")).
			Only(ctx)
		require.NoError(t, err)
		var successPayload map[string]any
		require.NoError(t, json.Unmarshal([]byte(successAudit.Detail), &successPayload))
		require.Equal(t, 0.005, successPayload["promotionCreditClawedBack"])
	})

	t.Run("gateway failure restores exact 0.005 without over-grant", func(t *testing.T) {
		oid := makeOrder("gwfail")
		order, err := client.PaymentOrder.Get(ctx, oid)
		require.NoError(t, err)

		restore := SetPaymentProviderFactoryForTest(func(string, string, map[string]string) (payment.Provider, error) {
			return refundBonusTestProvider{refundErr: errors.New("gateway timeout")}, nil
		})
		defer restore()

		userRepo := &mockUserRepo{
			getByIDUser: &User{ID: order.UserID, Balance: 150},
			deductAvailableBalanceFn: func(_ context.Context, _ int64, amt float64) (float64, error) {
				return amt, nil
			},
			updateBalanceFn: func(_ context.Context, _ int64, _ float64) error {
				return nil
			},
		}
		promoRepo := &statefulPromoCreditRepoStub{remaining: decimal.RequireFromString("0.005")}
		svc := &PaymentService{
			entClient:           client,
			loadBalancer:        payment.NewDefaultLoadBalancer(client, nil),
			configService:       &PaymentConfigService{entClient: client},
			userRepo:            userRepo,
			promotionCreditRepo: promoRepo,
		}

		plan, early, err := svc.PrepareRefund(ctx, oid, 120, "sub-cent fail", false, true)
		require.NoError(t, err)
		require.Nil(t, early)

		res, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.False(t, res.Success)
		require.Len(t, promoRepo.grantCalls, 1)
		require.Equal(t, 0.005, promoRepo.grantCalls[0].amount, "rollback must re-grant exact 0.005, not 0.01")
		require.True(t, promoRepo.remaining.Equal(decimal.RequireFromString("0.005")), "remaining must return to exact 0.005 without over-grant")
	})

	t.Run("pending refund hold persists exact 0.005 and failed finalization restores exact 0.005", func(t *testing.T) {
		oid := makeOrder("pendingfail")
		order, err := client.PaymentOrder.Get(ctx, oid)
		require.NoError(t, err)

		restore := SetPaymentProviderFactoryForTest(func(string, string, map[string]string) (payment.Provider, error) {
			return refundBonusQueryTestProvider{
				refundBonusTestProvider: refundBonusTestProvider{
					refundResp: &payment.RefundResponse{Status: payment.ProviderStatusPending, RefundID: "rf-pending-005"},
				},
				queryResp: &payment.RefundResponse{Status: payment.ProviderStatusFailed, RefundID: "rf-pending-005"},
			}, nil
		})
		defer restore()

		userRepo := &mockUserRepo{
			getByIDUser: &User{ID: order.UserID, Balance: 150},
			deductAvailableBalanceFn: func(_ context.Context, _ int64, amt float64) (float64, error) {
				return amt, nil
			},
			updateBalanceFn: func(_ context.Context, _ int64, _ float64) error {
				return nil
			},
		}
		promoRepo := &statefulPromoCreditRepoStub{remaining: decimal.RequireFromString("0.005")}
		svc := &PaymentService{
			entClient:           client,
			loadBalancer:        payment.NewDefaultLoadBalancer(client, nil),
			configService:       &PaymentConfigService{entClient: client},
			userRepo:            userRepo,
			promotionCreditRepo: promoRepo,
		}

		plan, early, err := svc.PrepareRefund(ctx, oid, 120, "sub-cent pending", false, true)
		require.NoError(t, err)
		require.Nil(t, early)

		pendingRes, err := svc.ExecuteRefund(ctx, plan)
		require.NoError(t, err)
		require.False(t, pendingRes.Success)
		require.True(t, promoRepo.remaining.IsZero())

		pendingAudit, err := client.PaymentAuditLog.Query().
			Where(paymentauditlog.OrderIDEQ(strconv.FormatInt(oid, 10)), paymentauditlog.ActionEQ("REFUND_PENDING")).
			Only(ctx)
		require.NoError(t, err)
		var pendingPayload map[string]any
		require.NoError(t, json.Unmarshal([]byte(pendingAudit.Detail), &pendingPayload))
		require.Equal(t, 0.005, pendingPayload["promotionCreditClawedBack"])

		finalRes, err := svc.QueryAndFinalizeRefund(ctx, oid)
		require.NoError(t, err)
		require.False(t, finalRes.Success)
		require.Len(t, promoRepo.grantCalls, 1)
		require.Equal(t, 0.005, promoRepo.grantCalls[0].amount)
		require.True(t, promoRepo.remaining.Equal(decimal.RequireFromString("0.005")))
	})
}
