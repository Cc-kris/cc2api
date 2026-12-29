package service

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/ent/paymentproviderinstance"
	"github.com/Wei-Shaw/sub2api/internal/payment"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	SettingPaymentEnabled      = "payment_enabled"
	SettingMinRechargeAmount   = "MIN_RECHARGE_AMOUNT"
	SettingMaxRechargeAmount   = "MAX_RECHARGE_AMOUNT"
	SettingQuickAmounts        = "PAYMENT_QUICK_AMOUNTS"
	SettingCustomAmountEnabled = "PAYMENT_CUSTOM_AMOUNT_ENABLED"
	SettingDailyRechargeLimit  = "DAILY_RECHARGE_LIMIT"
	SettingOrderTimeoutMinutes = "ORDER_TIMEOUT_MINUTES"
	SettingMaxPendingOrders    = "MAX_PENDING_ORDERS"
	SettingEnabledPaymentTypes = "ENABLED_PAYMENT_TYPES"
	SettingLoadBalanceStrategy = "LOAD_BALANCE_STRATEGY"
	SettingBalancePayDisabled  = "BALANCE_PAYMENT_DISABLED"
	SettingBalanceRechargeMult = "BALANCE_RECHARGE_MULTIPLIER"
	// SettingSubscriptionCNYConversionEnabled enables CNY conversion for subscription orders
	// using the immutable Finance FX rate table (ResolveFXRateAt). Defaults to false.
	SettingSubscriptionCNYConversionEnabled = "SUBSCRIPTION_CNY_CONVERSION_ENABLED"
	SettingRechargeFeeRate                  = "RECHARGE_FEE_RATE"
	SettingProductNamePrefix                = "PRODUCT_NAME_PREFIX"
	SettingProductNameSuffix                = "PRODUCT_NAME_SUFFIX"
	SettingHelpImageURL                     = "PAYMENT_HELP_IMAGE_URL"
	SettingHelpText                         = "PAYMENT_HELP_TEXT"
	SettingCancelRateLimitOn                = "CANCEL_RATE_LIMIT_ENABLED"
	SettingCancelRateLimitMax               = "CANCEL_RATE_LIMIT_MAX"
	SettingCancelWindowSize                 = "CANCEL_RATE_LIMIT_WINDOW"
	SettingCancelWindowUnit                 = "CANCEL_RATE_LIMIT_UNIT"
	SettingCancelWindowMode                 = "CANCEL_RATE_LIMIT_WINDOW_MODE"
	SettingAlipayForceQRCode                = "ALIPAY_FORCE_QRCODE"
	SettingAlipayMobilePrecreateDeepLink    = "ALIPAY_MOBILE_PRECREATE_DEEP_LINK"
)

// Default values for payment configuration settings.
const (
	defaultOrderTimeoutMin             = 30
	defaultMaxPendingOrders            = 3
	paymentConfigUpdateAdvisoryLockKey = "payment_config_quick_custom"
)

// PaymentConfig holds the payment system configuration.
type PaymentConfig struct {
	Enabled                          bool      `json:"enabled"`
	MinAmount                        float64   `json:"min_amount"`
	MaxAmount                        float64   `json:"max_amount"`
	QuickAmounts                     []float64 `json:"quick_amounts"`
	CustomAmountEnabled              bool      `json:"custom_amount_enabled"`
	DailyLimit                       float64   `json:"daily_limit"`
	OrderTimeoutMin                  int       `json:"order_timeout_minutes"`
	MaxPendingOrders                 int       `json:"max_pending_orders"`
	EnabledTypes                     []string  `json:"enabled_payment_types"`
	BalanceDisabled                  bool      `json:"balance_disabled"`
	SubscriptionEnabled              bool      `json:"subscription_enabled"`
	BalanceRechargeMultiplier        float64   `json:"balance_recharge_multiplier"`
	SubscriptionCNYConversionEnabled bool      `json:"subscription_cny_conversion_enabled"`
	RechargeFeeRate                  float64   `json:"recharge_fee_rate"`
	// RechargeBonusTiers 余额充值优惠阶梯（按 MinAmount 升序）；空表示无优惠。
	RechargeBonusTiers []RechargeBonusTier `json:"recharge_bonus_tiers"`
	// RechargeBonusMode 阶梯模式：bonus（赠金）/ discount（折扣），已归一化。
	RechargeBonusMode string `json:"recharge_bonus_mode"`
	// RechargeBonusNotice 充值页展示的 Markdown 活动文案；空表示不展示。
	RechargeBonusNotice  string `json:"recharge_bonus_notice"`
	LoadBalanceStrategy  string `json:"load_balance_strategy"`
	ProductNamePrefix    string `json:"product_name_prefix"`
	ProductNameSuffix    string `json:"product_name_suffix"`
	HelpImageURL         string `json:"help_image_url"`
	HelpText             string `json:"help_text"`
	StripePublishableKey string `json:"stripe_publishable_key,omitempty"`

	// Cancel rate limit settings
	CancelRateLimitEnabled bool   `json:"cancel_rate_limit_enabled"`
	CancelRateLimitMax     int    `json:"cancel_rate_limit_max"`
	CancelRateLimitWindow  int    `json:"cancel_rate_limit_window"`
	CancelRateLimitUnit    string `json:"cancel_rate_limit_unit"`
	CancelRateLimitMode    string `json:"cancel_rate_limit_window_mode"`

	// Force Alipay mobile users to use QR code instead of mobile redirect
	AlipayForceQRCode bool `json:"alipay_force_qrcode"`
	// Use Alipay face-to-face precreate and an app deep link on mobile clients.
	AlipayMobilePrecreateDeepLink bool `json:"alipay_mobile_precreate_deep_link"`
}

// UpdatePaymentConfigRequest contains fields to update payment configuration.
type UpdatePaymentConfigRequest struct {
	Enabled                          *bool      `json:"enabled"`
	MinAmount                        *float64   `json:"min_amount"`
	MaxAmount                        *float64   `json:"max_amount"`
	QuickAmounts                     *[]float64 `json:"quick_amounts"`
	CustomAmountEnabled              *bool      `json:"custom_amount_enabled"`
	DailyLimit                       *float64   `json:"daily_limit"`
	OrderTimeoutMin                  *int       `json:"order_timeout_minutes"`
	MaxPendingOrders                 *int       `json:"max_pending_orders"`
	EnabledTypes                     []string   `json:"enabled_payment_types"`
	BalanceDisabled                  *bool      `json:"balance_disabled"`
	BalanceRechargeMultiplier        *float64   `json:"balance_recharge_multiplier"`
	SubscriptionCNYConversionEnabled *bool      `json:"subscription_cny_conversion_enabled"`
	RechargeFeeRate                  *float64   `json:"recharge_fee_rate"`
	// RechargeBonusTiers nil 表示不更新；空切片表示清空阶梯。
	RechargeBonusTiers  *[]RechargeBonusTier `json:"recharge_bonus_tiers"`
	RechargeBonusMode   *string              `json:"recharge_bonus_mode"`
	RechargeBonusNotice *string              `json:"recharge_bonus_notice"`
	LoadBalanceStrategy *string              `json:"load_balance_strategy"`
	ProductNamePrefix   *string              `json:"product_name_prefix"`
	ProductNameSuffix   *string              `json:"product_name_suffix"`
	HelpImageURL        *string              `json:"help_image_url"`
	HelpText            *string              `json:"help_text"`

	// Cancel rate limit settings
	CancelRateLimitEnabled *bool   `json:"cancel_rate_limit_enabled"`
	CancelRateLimitMax     *int    `json:"cancel_rate_limit_max"`
	CancelRateLimitWindow  *int    `json:"cancel_rate_limit_window"`
	CancelRateLimitUnit    *string `json:"cancel_rate_limit_unit"`
	CancelRateLimitMode    *string `json:"cancel_rate_limit_window_mode"`

	// Force Alipay mobile users to use QR code instead of mobile redirect
	AlipayForceQRCode *bool `json:"alipay_force_qrcode"`
	// Use Alipay face-to-face precreate and an app deep link on mobile clients.
	AlipayMobilePrecreateDeepLink *bool `json:"alipay_mobile_precreate_deep_link"`

	VisibleMethodAlipaySource  *string `json:"payment_visible_method_alipay_source"`
	VisibleMethodWxpaySource   *string `json:"payment_visible_method_wxpay_source"`
	VisibleMethodAlipayEnabled *bool   `json:"payment_visible_method_alipay_enabled"`
	VisibleMethodWxpayEnabled  *bool   `json:"payment_visible_method_wxpay_enabled"`
}

// MethodLimits holds per-payment-type limits.
type MethodLimits struct {
	PaymentType string  `json:"payment_type"`
	DisplayName string  `json:"display_name,omitempty"`
	Currency    string  `json:"currency"`
	FeeRate     float64 `json:"fee_rate"`
	DailyLimit  float64 `json:"daily_limit"`
	SingleMin   float64 `json:"single_min"`
	SingleMax   float64 `json:"single_max"`
}

// MethodLimitsResponse is the full response for the user-facing /limits API.
// It includes per-method limits and the global widest range (union of all methods).
type MethodLimitsResponse struct {
	Methods   map[string]MethodLimits `json:"methods"`
	GlobalMin float64                 `json:"global_min"` // 0 = no minimum
	GlobalMax float64                 `json:"global_max"` // 0 = no maximum
}

type CreateProviderInstanceRequest struct {
	ProviderKey     string            `json:"provider_key"`
	Name            string            `json:"name"`
	Config          map[string]string `json:"config"`
	SupportedTypes  []string          `json:"supported_types"`
	Enabled         bool              `json:"enabled"`
	PaymentMode     string            `json:"payment_mode"`
	SortOrder       int               `json:"sort_order"`
	Limits          string            `json:"limits"`
	RefundEnabled   bool              `json:"refund_enabled"`
	AllowUserRefund bool              `json:"allow_user_refund"`
}

type UpdateProviderInstanceRequest struct {
	Name            *string           `json:"name"`
	Config          map[string]string `json:"config"`
	SupportedTypes  []string          `json:"supported_types"`
	Enabled         *bool             `json:"enabled"`
	PaymentMode     *string           `json:"payment_mode"`
	SortOrder       *int              `json:"sort_order"`
	Limits          *string           `json:"limits"`
	RefundEnabled   *bool             `json:"refund_enabled"`
	AllowUserRefund *bool             `json:"allow_user_refund"`
}
type CreatePlanRequest struct {
	GroupID       int64    `json:"group_id"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Price         float64  `json:"price"`
	OriginalPrice *float64 `json:"original_price"`
	Currency      string   `json:"currency"`
	ValidityDays  int      `json:"validity_days"`
	ValidityUnit  string   `json:"validity_unit"`
	Features      string   `json:"features"`
	ProductName   string   `json:"product_name"`
	ForSale       bool     `json:"for_sale"`
	SortOrder     int      `json:"sort_order"`
}

type UpdatePlanRequest struct {
	GroupID       *int64   `json:"group_id"`
	Name          *string  `json:"name"`
	Description   *string  `json:"description"`
	Price         *float64 `json:"price"`
	OriginalPrice *float64 `json:"original_price"`
	Currency      *string  `json:"currency"`
	ValidityDays  *int     `json:"validity_days"`
	ValidityUnit  *string  `json:"validity_unit"`
	Features      *string  `json:"features"`
	ProductName   *string  `json:"product_name"`
	ForSale       *bool    `json:"for_sale"`
	SortOrder     *int     `json:"sort_order"`
}

// PaymentConfigService manages payment configuration and CRUD for
// provider instances, channels, and subscription plans.
type PaymentConfigService struct {
	entClient     *dbent.Client
	settingRepo   SettingRepository
	encryptionKey []byte
	onUpdate      func()
	updateMu      sync.Mutex
}

// NewPaymentConfigService creates a new PaymentConfigService.
func NewPaymentConfigService(entClient *dbent.Client, settingRepo SettingRepository, encryptionKey []byte) *PaymentConfigService {
	return &PaymentConfigService{entClient: entClient, settingRepo: settingRepo, encryptionKey: encryptionKey}
}

// SetOnUpdateCallback registers the public-settings cache invalidation hook.
func (s *PaymentConfigService) SetOnUpdateCallback(callback func()) {
	s.onUpdate = callback
}

// IsPaymentEnabled returns whether the payment system is enabled.
func (s *PaymentConfigService) IsPaymentEnabled(ctx context.Context) bool {
	val, err := s.settingRepo.GetValue(ctx, SettingPaymentEnabled)
	if err != nil {
		return false
	}
	return val == "true"
}

// GetPaymentConfig returns the full payment configuration.
func (s *PaymentConfigService) GetPaymentConfig(ctx context.Context) (*PaymentConfig, error) {
	keys := []string{
		SettingPaymentEnabled, SettingMinRechargeAmount, SettingMaxRechargeAmount,
		SettingQuickAmounts, SettingCustomAmountEnabled,
		SettingDailyRechargeLimit, SettingOrderTimeoutMinutes, SettingMaxPendingOrders,
		SettingEnabledPaymentTypes, SettingBalancePayDisabled, SettingBalanceRechargeMult,
		SettingSubscriptionCNYConversionEnabled, SettingRechargeFeeRate, SettingLoadBalanceStrategy,
		SettingRechargeBonusTiers, SettingRechargeBonusMode, SettingRechargeBonusNotice,
		SettingProductNamePrefix, SettingProductNameSuffix,
		SettingHelpImageURL, SettingHelpText,
		SettingCancelRateLimitOn, SettingCancelRateLimitMax,
		SettingCancelWindowSize, SettingCancelWindowUnit, SettingCancelWindowMode,
		SettingAlipayForceQRCode, SettingAlipayMobilePrecreateDeepLink,
		SettingPaymentVisibleMethodAlipayEnabled, SettingPaymentVisibleMethodAlipaySource,
		SettingPaymentVisibleMethodWxpayEnabled, SettingPaymentVisibleMethodWxpaySource,
		SettingKeySubscriptionEnabled, SettingKeyPurchaseSubscriptionEnabled,
	}
	vals, err := s.settingRepo.GetMultiple(ctx, keys)
	if err != nil {
		return nil, fmt.Errorf("get payment config settings: %w", err)
	}
	cfg := s.parsePaymentConfig(vals)
	// Load Stripe publishable key from the first enabled Stripe provider instance
	cfg.StripePublishableKey = s.getStripePublishableKey(ctx)
	return cfg, nil
}

func (s *PaymentConfigService) parsePaymentConfig(vals map[string]string) *PaymentConfig {
	cfg := &PaymentConfig{
		Enabled:                          vals[SettingPaymentEnabled] == "true",
		MinAmount:                        pcParseFloat(vals[SettingMinRechargeAmount], 1),
		MaxAmount:                        pcParseFloat(vals[SettingMaxRechargeAmount], 0),
		QuickAmounts:                     parseQuickAmounts(vals[SettingQuickAmounts]),
		CustomAmountEnabled:              vals[SettingCustomAmountEnabled] == "true",
		DailyLimit:                       pcParseFloat(vals[SettingDailyRechargeLimit], 0),
		OrderTimeoutMin:                  pcParseInt(vals[SettingOrderTimeoutMinutes], defaultOrderTimeoutMin),
		MaxPendingOrders:                 pcParseInt(vals[SettingMaxPendingOrders], defaultMaxPendingOrders),
		BalanceDisabled:                  vals[SettingBalancePayDisabled] == "true",
		SubscriptionEnabled:              resolveSubscriptionEnabledSetting(vals),
		BalanceRechargeMultiplier:        normalizeBalanceRechargeMultiplier(pcParseFloat(vals[SettingBalanceRechargeMult], defaultBalanceRechargeMultiplier)),
		SubscriptionCNYConversionEnabled: vals[SettingSubscriptionCNYConversionEnabled] == "true",
		RechargeFeeRate:                  pcParseFloat(vals[SettingRechargeFeeRate], 0),
		RechargeBonusTiers:               parseRechargeBonusTiers(vals[SettingRechargeBonusTiers]),
		RechargeBonusNotice:              vals[SettingRechargeBonusNotice],
		LoadBalanceStrategy:              vals[SettingLoadBalanceStrategy],
		ProductNamePrefix:                vals[SettingProductNamePrefix],
		ProductNameSuffix:                vals[SettingProductNameSuffix],
		HelpImageURL:                     vals[SettingHelpImageURL],
		HelpText:                         vals[SettingHelpText],

		CancelRateLimitEnabled: vals[SettingCancelRateLimitOn] == "true",
		CancelRateLimitMax:     pcParseInt(vals[SettingCancelRateLimitMax], 10),
		CancelRateLimitWindow:  pcParseInt(vals[SettingCancelWindowSize], 1),
		CancelRateLimitUnit:    vals[SettingCancelWindowUnit],
		CancelRateLimitMode:    vals[SettingCancelWindowMode],

		AlipayForceQRCode:             vals[SettingAlipayForceQRCode] == "true",
		AlipayMobilePrecreateDeepLink: vals[SettingAlipayMobilePrecreateDeepLink] == "true",
	}
	cfg.RechargeBonusMode, _ = NormalizeRechargeBonusMode(vals[SettingRechargeBonusMode])
	cfg.AlipayMobilePrecreateDeepLink = pcEnvBoolOverride(
		SettingAlipayMobilePrecreateDeepLink,
		cfg.AlipayMobilePrecreateDeepLink,
	)
	if cfg.LoadBalanceStrategy == "" {
		cfg.LoadBalanceStrategy = payment.DefaultLoadBalanceStrategy
	}
	if raw := vals[SettingEnabledPaymentTypes]; raw != "" {
		types := make([]string, 0, len(strings.Split(raw, ",")))
		for _, t := range strings.Split(raw, ",") {
			t = strings.TrimSpace(t)
			if t != "" {
				types = append(types, t)
			}
		}
		cfg.EnabledTypes = NormalizeVisibleMethods(types)
	}
	return cfg
}

func pcEnvBoolOverride(key string, fallback bool) bool {
	raw, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(raw) == "" {
		return fallback
	}
	value, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return value
}

// getStripePublishableKey finds the publishable key from the first enabled Stripe provider instance.
func (s *PaymentConfigService) getStripePublishableKey(ctx context.Context) string {
	if s.entClient == nil {
		return ""
	}
	instances, err := s.entClient.PaymentProviderInstance.Query().
		Where(
			paymentproviderinstance.EnabledEQ(true),
			paymentproviderinstance.ProviderKeyEQ(payment.TypeStripe),
		).Limit(1).All(ctx)
	if err != nil || len(instances) == 0 {
		return ""
	}
	cfg, err := s.decryptConfig(instances[0].Config)
	if err != nil || cfg == nil {
		return ""
	}
	return cfg[payment.ConfigKeyPublishableKey]
}

// ValidateUpdatePaymentConfig validates a payment config update against current stored
// settings without writing any changes. Callers that persist non-payment settings first
// (such as PUT /api/v1/admin/settings) should call this beforehand to avoid partial commits.
func (s *PaymentConfigService) ValidateUpdatePaymentConfig(ctx context.Context, req UpdatePaymentConfigRequest) error {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()

	neededKeys := paymentConfigCrossValidationKeys(req)
	stored := map[string]string{}
	if len(neededKeys) > 0 && s != nil && s.settingRepo != nil {
		var err error
		stored, err = s.settingRepo.GetMultiple(ctx, neededKeys)
		if err != nil {
			return fmt.Errorf("get payment config settings for validation: %w", err)
		}
	}
	_, err := buildPaymentConfigUpdatesFromStored(req, stored)
	return err
}

// NotifyUpdated invokes the registered cache invalidation callback.
// Callers that use PersistPaymentConfigWithExtraSettings while holding an outer mutex
// should call NotifyUpdated after releasing that mutex.
func (s *PaymentConfigService) NotifyUpdated() {
	if s != nil && s.onUpdate != nil {
		s.onUpdate()
	}
}

// PersistPaymentConfigWithExtraSettings validates req against current stored payment settings
// and writes both payment settings and extraSettings atomically inside a single serialized
// critical section (updateMu + TransactionalSettingWriter with PostgreSQL advisory lock).
// If validation fails, neither payment settings nor extraSettings are written.
// Returns whether any payment setting was persisted.
func (s *PaymentConfigService) PersistPaymentConfigWithExtraSettings(
	ctx context.Context,
	req UpdatePaymentConfigRequest,
	extraSettings map[string]string,
) (bool, error) {
	neededKeys := paymentConfigCrossValidationKeys(req)
	paymentUpdated := false

	mergeUpdates := func(paymentUpdates map[string]string) map[string]string {
		if len(extraSettings) == 0 {
			return paymentUpdates
		}
		merged := make(map[string]string, len(extraSettings)+len(paymentUpdates))
		for k, v := range extraSettings {
			merged[k] = v
		}
		for k, v := range paymentUpdates {
			merged[k] = v
		}
		return merged
	}

	s.updateMu.Lock()
	defer s.updateMu.Unlock()

	if txWriter, ok := s.settingRepo.(TransactionalSettingWriter); ok {
		err := txWriter.RunSettingsUpdateTx(ctx, paymentConfigUpdateAdvisoryLockKey, neededKeys, func(stored map[string]string) (map[string]string, error) {
			paymentUpdates, err := buildPaymentConfigUpdatesFromStored(req, stored)
			if err != nil {
				return nil, err
			}
			if len(paymentUpdates) > 0 {
				paymentUpdated = true
			}
			return mergeUpdates(paymentUpdates), nil
		})
		if err != nil {
			return false, err
		}
		return paymentUpdated, nil
	}

	stored := map[string]string{}
	if len(neededKeys) > 0 && s.settingRepo != nil {
		var err error
		stored, err = s.settingRepo.GetMultiple(ctx, neededKeys)
		if err != nil {
			return false, fmt.Errorf("get payment config settings: %w", err)
		}
	}
	paymentUpdates, err := buildPaymentConfigUpdatesFromStored(req, stored)
	if err != nil {
		return false, err
	}
	merged := mergeUpdates(paymentUpdates)
	if len(merged) == 0 {
		return false, nil
	}
	if err := s.settingRepo.SetMultiple(ctx, merged); err != nil {
		return false, err
	}
	return len(paymentUpdates) > 0, nil
}

// UpdatePaymentConfigWithExtraSettings atomically validates and commits payment settings
// together with extraSettings, then triggers the cache invalidation callback on success.
func (s *PaymentConfigService) UpdatePaymentConfigWithExtraSettings(
	ctx context.Context,
	req UpdatePaymentConfigRequest,
	extraSettings map[string]string,
) error {
	paymentUpdated, err := s.PersistPaymentConfigWithExtraSettings(ctx, req, extraSettings)
	if err != nil {
		return err
	}
	if paymentUpdated {
		s.NotifyUpdated()
	}
	return nil
}

// UpdatePaymentConfig updates the payment configuration settings atomically.
// Paired settings (QuickAmounts + CustomAmountEnabled, RechargeBonusTiers + RechargeBonusMode)
// are serialized both in-process via updateMu and across instances via TransactionalSettingWriter
// (PostgreSQL pg_advisory_xact_lock inside a single DB transaction).
func (s *PaymentConfigService) UpdatePaymentConfig(ctx context.Context, req UpdatePaymentConfigRequest) error {
	return s.UpdatePaymentConfigWithExtraSettings(ctx, req, nil)
}

func paymentConfigCrossValidationKeys(req UpdatePaymentConfigRequest) []string {
	keys := make([]string, 0, 4)
	if (req.QuickAmounts == nil) != (req.CustomAmountEnabled == nil) {
		keys = append(keys, SettingQuickAmounts, SettingCustomAmountEnabled)
	}
	if (req.RechargeBonusTiers == nil) != (req.RechargeBonusMode == nil) {
		keys = append(keys, SettingRechargeBonusTiers, SettingRechargeBonusMode)
	}
	return keys
}

// buildPaymentConfigUpdatesFromStored validates req against stored peer values and builds
// the key/value map to persist.
// NOTE: This function exceeds 30 lines because each field requires an independent
// nil-check before serialisation — this is inherent to patch-style update patterns
// and cannot be meaningfully decomposed without introducing unnecessary abstraction.
func buildPaymentConfigUpdatesFromStored(req UpdatePaymentConfigRequest, stored map[string]string) (map[string]string, error) {
	if req.BalanceRechargeMultiplier != nil {
		v := *req.BalanceRechargeMultiplier
		if math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 {
			return nil, infraerrors.BadRequest("INVALID_BALANCE_RECHARGE_MULTIPLIER", "balance recharge multiplier must be greater than 0")
		}
		if balanceRechargeMultiplierHasExcessPrecision(v) {
			return nil, infraerrors.BadRequest("INVALID_BALANCE_RECHARGE_MULTIPLIER", "balance recharge multiplier allows at most 6 decimal places")
		}
	}
	if req.RechargeFeeRate != nil {
		v := *req.RechargeFeeRate
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 100 {
			return nil, infraerrors.BadRequest("INVALID_RECHARGE_FEE_RATE", "recharge fee rate must be between 0 and 100")
		}
		// Enforce max 2 decimal places
		if math.Round(v*100) != v*100 {
			return nil, infraerrors.BadRequest("INVALID_RECHARGE_FEE_RATE", "recharge fee rate allows at most 2 decimal places")
		}
	}
	quickAmountsValue, err := resolveQuickAmountsUpdateFromStored(req, stored)
	if err != nil {
		return nil, err
	}
	rechargeBonusTiersValue, rechargeBonusModeValue, err := resolveRechargeBonusUpdateFromStored(req, stored)
	if err != nil {
		return nil, err
	}
	if req.RechargeBonusNotice != nil {
		if err := validateRechargeBonusNotice(*req.RechargeBonusNotice); err != nil {
			return nil, infraerrors.BadRequest("INVALID_RECHARGE_BONUS_NOTICE", err.Error())
		}
	}
	m := make(map[string]string)
	if req.Enabled != nil {
		m[SettingPaymentEnabled] = formatBoolOrEmpty(req.Enabled)
	}
	if req.MinAmount != nil {
		m[SettingMinRechargeAmount] = formatPositiveFloat(req.MinAmount)
	}
	if req.MaxAmount != nil {
		m[SettingMaxRechargeAmount] = formatPositiveFloat(req.MaxAmount)
	}
	if req.QuickAmounts != nil {
		m[SettingQuickAmounts] = quickAmountsValue
	}
	if req.CustomAmountEnabled != nil {
		m[SettingCustomAmountEnabled] = formatBoolOrEmpty(req.CustomAmountEnabled)
	}
	if req.DailyLimit != nil {
		m[SettingDailyRechargeLimit] = formatPositiveFloat(req.DailyLimit)
	}
	if req.OrderTimeoutMin != nil {
		m[SettingOrderTimeoutMinutes] = formatPositiveInt(req.OrderTimeoutMin)
	}
	if req.MaxPendingOrders != nil {
		m[SettingMaxPendingOrders] = formatPositiveInt(req.MaxPendingOrders)
	}
	if req.EnabledTypes != nil {
		m[SettingEnabledPaymentTypes] = strings.Join(req.EnabledTypes, ",")
	}
	if req.BalanceDisabled != nil {
		m[SettingBalancePayDisabled] = formatBoolOrEmpty(req.BalanceDisabled)
	}
	if req.BalanceRechargeMultiplier != nil {
		m[SettingBalanceRechargeMult] = formatBalanceRechargeMultiplier(req.BalanceRechargeMultiplier)
	}
	if req.SubscriptionCNYConversionEnabled != nil {
		m[SettingSubscriptionCNYConversionEnabled] = formatBoolOrEmpty(req.SubscriptionCNYConversionEnabled)
	}
	if req.RechargeFeeRate != nil {
		m[SettingRechargeFeeRate] = formatNonNegativeFloat(req.RechargeFeeRate)
	}
	if req.RechargeBonusTiers != nil {
		m[SettingRechargeBonusTiers] = rechargeBonusTiersValue
	}
	if req.RechargeBonusMode != nil {
		m[SettingRechargeBonusMode] = rechargeBonusModeValue
	}
	if req.RechargeBonusNotice != nil {
		m[SettingRechargeBonusNotice] = strings.TrimSpace(*req.RechargeBonusNotice)
	}
	if req.LoadBalanceStrategy != nil {
		m[SettingLoadBalanceStrategy] = derefStr(req.LoadBalanceStrategy)
	}
	if req.ProductNamePrefix != nil {
		m[SettingProductNamePrefix] = derefStr(req.ProductNamePrefix)
	}
	if req.ProductNameSuffix != nil {
		m[SettingProductNameSuffix] = derefStr(req.ProductNameSuffix)
	}
	if req.HelpImageURL != nil {
		m[SettingHelpImageURL] = derefStr(req.HelpImageURL)
	}
	if req.HelpText != nil {
		m[SettingHelpText] = derefStr(req.HelpText)
	}
	if req.CancelRateLimitEnabled != nil {
		m[SettingCancelRateLimitOn] = formatBoolOrEmpty(req.CancelRateLimitEnabled)
	}
	if req.CancelRateLimitMax != nil {
		m[SettingCancelRateLimitMax] = formatPositiveInt(req.CancelRateLimitMax)
	}
	if req.CancelRateLimitWindow != nil {
		m[SettingCancelWindowSize] = formatPositiveInt(req.CancelRateLimitWindow)
	}
	if req.CancelRateLimitUnit != nil {
		m[SettingCancelWindowUnit] = derefStr(req.CancelRateLimitUnit)
	}
	if req.CancelRateLimitMode != nil {
		m[SettingCancelWindowMode] = derefStr(req.CancelRateLimitMode)
	}
	if req.AlipayForceQRCode != nil {
		m[SettingAlipayForceQRCode] = formatBoolOrEmpty(req.AlipayForceQRCode)
	}
	if req.AlipayMobilePrecreateDeepLink != nil {
		m[SettingAlipayMobilePrecreateDeepLink] = formatBoolOrEmpty(req.AlipayMobilePrecreateDeepLink)
	}
	if req.VisibleMethodAlipaySource != nil {
		m[SettingPaymentVisibleMethodAlipaySource] = derefStr(req.VisibleMethodAlipaySource)
	}
	if req.VisibleMethodWxpaySource != nil {
		m[SettingPaymentVisibleMethodWxpaySource] = derefStr(req.VisibleMethodWxpaySource)
	}
	if req.VisibleMethodAlipayEnabled != nil {
		m[SettingPaymentVisibleMethodAlipayEnabled] = formatBoolOrEmpty(req.VisibleMethodAlipayEnabled)
	}
	if req.VisibleMethodWxpayEnabled != nil {
		m[SettingPaymentVisibleMethodWxpayEnabled] = formatBoolOrEmpty(req.VisibleMethodWxpayEnabled)
	}
	return m, nil
}

const balanceRechargeMultiplierMaxDecimals = 6

func balanceRechargeMultiplierHasExcessPrecision(v float64) bool {
	scaled := v * math.Pow(10, balanceRechargeMultiplierMaxDecimals)
	return math.Abs(scaled-math.Round(scaled)) > 1e-6
}

func formatBalanceRechargeMultiplier(v *float64) string {
	if v == nil || *v <= 0 {
		return "" // empty → parsePaymentConfig uses default
	}
	rounded := math.Round(*v*math.Pow(10, balanceRechargeMultiplierMaxDecimals)) / math.Pow(10, balanceRechargeMultiplierMaxDecimals)
	return strconv.FormatFloat(rounded, 'f', -1, 64)
}

func formatBoolOrEmpty(v *bool) string {
	if v == nil {
		return ""
	}
	return strconv.FormatBool(*v)
}

func formatPositiveFloat(v *float64) string {
	if v == nil || *v <= 0 {
		return "" // empty → parsePaymentConfig uses default
	}
	return strconv.FormatFloat(*v, 'f', 2, 64)
}

func formatNonNegativeFloat(v *float64) string {
	if v == nil || *v < 0 {
		return ""
	}
	return strconv.FormatFloat(*v, 'f', 2, 64)
}

func formatPositiveInt(v *int) string {
	if v == nil || *v <= 0 {
		return ""
	}
	return strconv.Itoa(*v)
}

func derefStr(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func splitTypes(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	result := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			result = append(result, p)
		}
	}
	return result
}

func joinTypes(types []string) string {
	return strings.Join(types, ",")
}

func pcParseFloat(s string, defaultVal float64) float64 {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return defaultVal
	}
	return v
}

func pcParseInt(s string, defaultVal int) int {
	if s == "" {
		return defaultVal
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return defaultVal
	}
	return v
}

func buildVisibleMethodSourceAvailability(instances []*dbent.PaymentProviderInstance) map[string]bool {
	available := make(map[string]bool, 4)
	for _, inst := range instances {
		switch inst.ProviderKey {
		case payment.TypeAlipay:
			if inst.SupportedTypes == "" || payment.InstanceSupportsType(inst.SupportedTypes, payment.TypeAlipay) || payment.InstanceSupportsType(inst.SupportedTypes, payment.TypeAlipayDirect) {
				available[VisibleMethodSourceOfficialAlipay] = true
			}
		case payment.TypeWxpay:
			if inst.SupportedTypes == "" || payment.InstanceSupportsType(inst.SupportedTypes, payment.TypeWxpay) || payment.InstanceSupportsType(inst.SupportedTypes, payment.TypeWxpayDirect) {
				available[VisibleMethodSourceOfficialWechat] = true
			}
		case payment.TypeEasyPay:
			for _, supportedType := range splitTypes(inst.SupportedTypes) {
				switch NormalizeVisibleMethod(supportedType) {
				case payment.TypeAlipay:
					available[VisibleMethodSourceEasyPayAlipay] = true
				case payment.TypeWxpay:
					available[VisibleMethodSourceEasyPayWechat] = true
				}
			}
		}
	}
	return available
}

func applyVisibleMethodRoutingToEnabledTypes(base []string, vals map[string]string, available map[string]bool) []string {
	shouldExpose := map[string]bool{
		payment.TypeAlipay: visibleMethodShouldBeExposed(payment.TypeAlipay, vals, available),
		payment.TypeWxpay:  visibleMethodShouldBeExposed(payment.TypeWxpay, vals, available),
	}

	seen := make(map[string]struct{}, len(base)+2)
	out := make([]string, 0, len(base)+2)
	appendType := func(paymentType string) {
		paymentType = NormalizeVisibleMethod(paymentType)
		if paymentType == "" {
			return
		}
		if _, ok := seen[paymentType]; ok {
			return
		}
		seen[paymentType] = struct{}{}
		out = append(out, paymentType)
	}

	for _, paymentType := range base {
		visibleMethod := NormalizeVisibleMethod(paymentType)
		switch visibleMethod {
		case payment.TypeAlipay, payment.TypeWxpay:
			if shouldExpose[visibleMethod] {
				appendType(visibleMethod)
			}
		default:
			appendType(visibleMethod)
		}
	}

	for _, visibleMethod := range []string{payment.TypeAlipay, payment.TypeWxpay} {
		if shouldExpose[visibleMethod] {
			appendType(visibleMethod)
		}
	}
	return out
}

func visibleMethodShouldBeExposed(method string, vals map[string]string, available map[string]bool) bool {
	enabledKey := visibleMethodEnabledSettingKey(method)
	sourceKey := visibleMethodSourceSettingKey(method)
	if enabledKey == "" || sourceKey == "" || vals[enabledKey] != "true" {
		return false
	}
	source := NormalizeVisibleMethodSource(method, vals[sourceKey])
	return source != "" && available[source]
}
