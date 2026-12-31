/**
 * Payment System Type Definitions
 */

// ==================== Enums / Union Types ====================

export type OrderStatus =
  | 'PENDING'
  | 'PAID'
  | 'RECHARGING'
  | 'COMPLETED'
  | 'EXPIRED'
  | 'CANCELLED'
  | 'FAILED'
  | 'REFUND_REQUESTED'
  | 'REFUNDING'
  | 'REFUND_PENDING'
  | 'PARTIALLY_REFUNDED'
  | 'REFUNDED'
  | 'REFUND_FAILED'

export type PaymentType = 'alipay' | 'wxpay' | 'alipay_direct' | 'wxpay_direct' | 'stripe' | 'easypay' | 'airwallex'

export type OrderType = 'balance' | 'subscription'

export type RechargeBonusMode = 'bonus' | 'discount'

export interface RechargeBonusTier {
  min_amount: number
  bonus_percent: number
}

// ==================== Configuration ====================

export interface PaymentConfig {
  payment_enabled: boolean
  min_amount: number
  max_amount: number
  quick_amounts?: number[]
  custom_amount_enabled?: boolean
  daily_limit: number
  max_pending_orders: number
  order_timeout_minutes: number
  balance_disabled: boolean
  balance_recharge_multiplier: number
  enabled_payment_types: PaymentType[]
  help_image_url: string
  help_text: string
  stripe_publishable_key: string
}

export interface MethodLimit {
  payment_type?: string
  display_name?: string
  currency?: string
  daily_limit: number
  daily_used?: number
  daily_remaining?: number
  single_min: number
  single_max: number
  fee_rate: number
  available?: boolean
}

/** Response from /payment/limits API */
export interface MethodLimitsResponse {
  methods: Record<string, MethodLimit>
  global_min: number  // widest min across all methods; 0 = no minimum
  global_max: number  // widest max across all methods; 0 = no maximum
}

/** Response from /payment/checkout-info API — single call for the payment page */
export interface CheckoutInfoResponse {
  methods: Record<string, MethodLimit>
  global_min: number
  global_max: number
  quick_amounts?: number[]
  custom_amount_enabled?: boolean
  plans: SubscriptionPlan[]
  balance_disabled: boolean
  subscription_enabled?: boolean
  balance_recharge_multiplier: number
  subscription_cny_conversion_enabled?: boolean
  subscription_cny_fx_rate_to_usd?: string | number | null
  recharge_fee_rate: number
  recharge_bonus_tiers?: RechargeBonusTier[]
  recharge_bonus_mode?: RechargeBonusMode
  recharge_bonus_notice?: string
  help_text: string
  help_image_url: string
  stripe_publishable_key: string
  /** When true, Alipay payments on mobile always show the QR code instead of redirecting */
  alipay_force_qrcode?: boolean
  /** When true, mobile official Alipay orders use precreate + app deep link with QR fallback */
  alipay_mobile_precreate_deep_link?: boolean
}

export interface SubscriptionCNYPreviewResponse {
  enabled: boolean
  rate_available: boolean
  fx_rate_version_id?: number
  fx_rate_to_usd?: string
  usd_to_cny_rate?: number
  effective_from?: string
  source?: string
  price_usd: number
  cny_base: number
  fee_rate: number
  cny_fee: number
  cny_total: number
}

// ==================== Orders ====================

export interface PaymentOrder {
  id: number
  user_id: number
  user_email?: string
  user_name?: string
  user_notes?: string | null
  amount: number
  pay_amount: number
  bonus_amount?: number
  fx_rate_version_id?: number | null
  fx_rate_to_usd?: string | number | null
  currency?: string
  fee_rate: number
  payment_type: string
  payment_trade_no?: string
  out_trade_no: string
  status: OrderStatus
  order_type: OrderType
  created_at: string
  expires_at: string
  paid_at?: string
  completed_at?: string
  failed_at?: string | null
  failed_reason?: string | null
  refund_amount: number
  refund_reason?: string
  refund_requested_at?: string
  refund_requested_by?: string | number | null
  refund_request_reason?: string
  plan_id?: number
  provider_instance_id?: string
  provider_key?: string | null
}

// ==================== Plans & Channels ====================

export interface SubscriptionPlan {
  id: number
  group_id: number
  group_platform?: string
  group_name?: string
  rate_multiplier?: number
  daily_limit_usd?: number | null
  weekly_limit_usd?: number | null
  monthly_limit_usd?: number | null
  supported_model_scopes?: string[]
  /** 分时高峰倍率（V09-R07 / AC17）；服务端按本地时间判定，前端仅展示。 */
  peak_rate_enabled?: boolean
  peak_start?: string
  peak_end?: string
  peak_rate_multiplier?: number
  name: string
  description: string
  price: number
  original_price?: number
  currency?: string
  validity_days: number
  validity_unit: string
  /** Stored as JSON string in backend; API layer should parse before use */
  features: string[]
  for_sale: boolean
  sort_order: number
  created_at?: string
  updated_at?: string
}

export interface PaymentChannel {
  id: number
  group_id?: number
  name: string
  platform: string
  rate_multiplier: number
  description: string
  models: string[]
  features: string[]
  enabled: boolean
}

// ==================== Providers ====================

export interface ProviderInstance {
  id: number
  provider_key: string
  name: string
  config: Record<string, string>
  supported_types: string[]
  enabled: boolean
  payment_mode: string
  refund_enabled: boolean
  allow_user_refund: boolean
  limits: string
  sort_order: number
}

// ==================== Request / Response ====================

export interface CreateOrderRequest {
  amount: number
  payment_type: string
  order_type: string
  plan_id?: number
  return_url?: string
  payment_source?: string
  openid?: string
  wechat_resume_token?: string
  is_mobile?: boolean
}

export type CreateOrderResultType = 'order_created' | 'confirming' | 'oauth_required' | 'jsapi_ready'

export interface WechatOAuthInfo {
  authorize_url?: string
  appid?: string
  openid?: string
  scope?: string
  state?: string
  redirect_url?: string
}

export interface WechatJSAPIPayload {
  appId?: string
  timeStamp?: string
  nonceStr?: string
  package?: string
  signType?: string
  paySign?: string
}

export interface CreateOrderResult {
  order_id: number
  amount: number
  pay_url?: string
  qr_code?: string
  client_secret?: string
  intent_id?: string
  currency?: string
  country_code?: string
  payment_env?: string
  pay_amount: number
  fee_rate: number
  expires_at: string
  result_type?: CreateOrderResultType
  payment_type?: string
  out_trade_no?: string
  payment_mode?: string
  resume_token?: string
  oauth?: WechatOAuthInfo
  jsapi?: WechatJSAPIPayload
  jsapi_payload?: WechatJSAPIPayload
}

export type CurrencyAmounts = Record<string, number>

export interface DailyStats {
  date: string
  amount: CurrencyAmounts
  count: number
}

export interface PaymentMethodStat {
  type: string
  amount: CurrencyAmounts
  count: number
}

export interface TopUserStat {
  user_id: number
  email: string
  amount: number
}

export type TopUsersByCurrency = Record<string, TopUserStat[]>

export interface DashboardStats {
  today_amount: CurrencyAmounts
  total_amount: CurrencyAmounts
  today_count: number
  total_count: number
  avg_amount: CurrencyAmounts
  pending_orders?: number
  daily_series: DailyStats[]
  payment_methods: PaymentMethodStat[]
  top_users: TopUsersByCurrency
}
