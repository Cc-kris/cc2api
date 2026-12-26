/**
 * Recharge bonus / discount quote & formatting utilities.
 *
 * Mirrors backend/internal/service/payment_recharge_bonus.go,
 * backend/internal/service/payment_amounts.go, and backend/internal/payment/{currency,fee}.go
 * using exact decimal arithmetic (BigInt scaled) to avoid IEEE-754 rounding drift.
 */

export type RechargeBonusMode = 'bonus' | 'discount'

export interface RechargeBonusTier {
  min_amount: number
  bonus_percent: number
}

export interface RechargeBonusQuote {
  /** Gateway payment base in payment currency (before fee). Equals original amount in bonus mode, discounted in discount mode. */
  payBase: number
  /** Total USD balance credited to user account (includes bonus). */
  credited: number
  /** Free USD amount: extra bonus in bonus mode, unpaid credited amount in discount mode. */
  bonus: number
  /** Matched tier percentage; 0 when no tier matches or discount is fail-safe disabled. */
  percent: number
  /** Effective normalized mode. */
  mode: RechargeBonusMode
}

export const DEFAULT_BALANCE_RECHARGE_MULTIPLIER = 1
export const BALANCE_RECHARGE_MULTIPLIER_MAX_DECIMALS = 6
export const MAX_RECHARGE_BONUS_TIERS = 20
export const MAX_RECHARGE_BONUS_PERCENT = 1000

const AMOUNT_EPSILON = 1e-9

const ZERO_DECIMAL_CURRENCIES = new Set([
  'BIF', 'CLP', 'DJF', 'GNF', 'JPY', 'KMF', 'KRW', 'MGA',
  'PYG', 'RWF', 'VND', 'VUV', 'XAF', 'XOF', 'XPF',
  'ISK', 'UGX',
])

const THREE_DECIMAL_CURRENCIES = new Set([
  'BHD', 'IQD', 'JOD', 'KWD', 'LYD', 'OMR', 'TND',
])

// ==================== Exact Decimal Helpers ====================

interface DecimalValue {
  /** Signed integer value = real * 10^(-scale) */
  coeff: bigint
  scale: number
}

function pow10(n: number): bigint {
  return 10n ** BigInt(n)
}

function parseDecimal(input: number | string): DecimalValue {
  if (typeof input === 'number') {
    if (!Number.isFinite(input)) return { coeff: 0n, scale: 0 }
    // Handle scientific notation from JS numbers (e.g. 1e-7)
    const str = input.toString()
    return parseDecimalString(str)
  }
  return parseDecimalString(input.trim())
}

function parseDecimalString(raw: string): DecimalValue {
  const s = raw.trim()
  if (!s) return { coeff: 0n, scale: 0 }
  const match = s.match(/^([+-]?)(\d+)(?:\.(\d+))?(?:[eE]([+-]?\d+))?$/)
  if (!match) return { coeff: 0n, scale: 0 }
  const sign = match[1] === '-' ? -1n : 1n
  const intPart = match[2]
  const fracPart = match[3] || ''
  const exp = match[4] ? parseInt(match[4], 10) : 0
  let coeff = BigInt(intPart + fracPart) * sign
  let scale = fracPart.length - exp
  if (scale < 0) {
    coeff *= pow10(-scale)
    scale = 0
  }
  return { coeff, scale }
}

function alignDecimals(a: DecimalValue, b: DecimalValue): [bigint, bigint, number] {
  if (a.scale === b.scale) return [a.coeff, b.coeff, a.scale]
  if (a.scale > b.scale) {
    return [a.coeff, b.coeff * pow10(a.scale - b.scale), a.scale]
  }
  return [a.coeff * pow10(b.scale - a.scale), b.coeff, b.scale]
}

function decAdd(a: DecimalValue, b: DecimalValue): DecimalValue {
  const [ac, bc, scale] = alignDecimals(a, b)
  return { coeff: ac + bc, scale }
}

function decSub(a: DecimalValue, b: DecimalValue): DecimalValue {
  const [ac, bc, scale] = alignDecimals(a, b)
  return { coeff: ac - bc, scale }
}

function decMul(a: DecimalValue, b: DecimalValue): DecimalValue {
  return { coeff: a.coeff * b.coeff, scale: a.scale + b.scale }
}

/** Round half-away-from-zero (matches shopspring/decimal.Round). */
function decRound(d: DecimalValue, digits: number): DecimalValue {
  if (d.scale <= digits) {
    return { coeff: d.coeff * pow10(digits - d.scale), scale: digits }
  }
  const shift = d.scale - digits
  const divisor = pow10(shift)
  const negative = d.coeff < 0n
  const abs = negative ? -d.coeff : d.coeff
  const q = abs / divisor
  const r = abs % divisor
  const half = divisor / 2n
  const rounded = r >= half ? q + 1n : q
  return { coeff: negative ? -rounded : rounded, scale: digits }
}

/** Round away from zero / ceiling for non-negative values (matches shopspring/decimal.RoundUp). */
function decRoundUp(d: DecimalValue, digits: number): DecimalValue {
  if (d.scale <= digits) {
    return { coeff: d.coeff * pow10(digits - d.scale), scale: digits }
  }
  const shift = d.scale - digits
  const divisor = pow10(shift)
  const negative = d.coeff < 0n
  const abs = negative ? -d.coeff : d.coeff
  const q = abs / divisor
  const r = abs % divisor
  const rounded = r > 0n ? q + 1n : q
  return { coeff: negative ? -rounded : rounded, scale: digits }
}

/** Divide a / b with precision `digits` rounded half-away-from-zero. */
function decDivRound(a: DecimalValue, b: DecimalValue, digits: number): DecimalValue {
  if (b.coeff === 0n) return { coeff: 0n, scale: digits }
  const extraScale = Math.max(0, digits + 2 + b.scale - a.scale)
  const num = a.coeff * pow10(extraScale)
  const resScale = a.scale + extraScale - b.scale
  const negative = (num < 0n) !== (b.coeff < 0n)
  const absNum = num < 0n ? -num : num
  const absDen = b.coeff < 0n ? -b.coeff : b.coeff
  const q = absNum / absDen
  const r = absNum % absDen
  // Use one extra rounding step for exact half-away-from-zero
  const exact = { coeff: negative ? -q : q, scale: resScale }
  if (resScale === digits) {
    const twiceR = r * 2n
    if (twiceR >= absDen) {
      return { coeff: negative ? -(q + 1n) : q + 1n, scale: digits }
    }
    return exact
  }
  // Carry remainder if tie at resScale -> digits
  const scaled = r * 2n >= absDen ? { coeff: negative ? -(q + 1n) : q + 1n, scale: resScale } : exact
  return decRound(scaled, digits)
}

function decToNumber(d: DecimalValue): number {
  if (d.scale === 0) return Number(d.coeff)
  const negative = d.coeff < 0n
  const abs = negative ? -d.coeff : d.coeff
  const str = abs.toString().padStart(d.scale + 1, '0')
  const intPart = str.slice(0, str.length - d.scale)
  const fracPart = str.slice(str.length - d.scale)
  return Number(`${negative ? '-' : ''}${intPart}.${fracPart}`)
}

// ==================== Public API ====================

export function currencyMaxFractionDigits(currency?: string | null): number {
  const code = String(currency || '').trim().toUpperCase()
  if (ZERO_DECIMAL_CURRENCIES.has(code)) return 0
  if (THREE_DECIMAL_CURRENCIES.has(code)) return 3
  return 2
}

export function roundToCurrency(value: number, currency?: string | null): number {
  if (!Number.isFinite(value)) return 0
  const digits = currencyMaxFractionDigits(currency)
  return decToNumber(decRound(parseDecimal(value), digits))
}

export function normalizeRechargeBonusMode(raw?: string | null): RechargeBonusMode {
  return String(raw || '').trim().toLowerCase() === 'discount' ? 'discount' : 'bonus'
}

export function isValidRechargeBonusMode(raw?: string | null): boolean {
  const normalized = String(raw || '').trim().toLowerCase()
  return normalized === '' || normalized === 'bonus' || normalized === 'discount'
}

export function normalizeBalanceRechargeMultiplier(multiplier?: number | null): number {
  if (multiplier == null || !Number.isFinite(multiplier) || multiplier <= 0) {
    return DEFAULT_BALANCE_RECHARGE_MULTIPLIER
  }
  return multiplier
}

export function hasAtMostDecimals(value: number | string, maxDecimals: number): boolean {
  const raw = String(value).trim()
  if (!raw || !/^\d+(?:\.\d+)?$/.test(raw)) return false
  const dotIdx = raw.indexOf('.')
  if (dotIdx === -1) return true
  const trimmedFrac = raw.slice(dotIdx + 1).replace(/0+$/, '')
  return trimmedFrac.length <= maxDecimals
}

export function formatRechargeMultiplier(value: number): string {
  if (!Number.isFinite(value) || value <= 0) return '1.00'
  const rounded = decRound(parseDecimal(value), BALANCE_RECHARGE_MULTIPLIER_MAX_DECIMALS)
  const negative = rounded.coeff < 0n
  const abs = negative ? -rounded.coeff : rounded.coeff
  const str = abs.toString().padStart(rounded.scale + 1, '0')
  const intPart = str.slice(0, str.length - rounded.scale)
  let fracPart = str.slice(str.length - rounded.scale).replace(/0+$/, '')
  if (fracPart.length < 2) fracPart = fracPart.padEnd(2, '0')
  return `${negative ? '-' : ''}${intPart}.${fracPart}`
}

export function formatBonusPercent(percent: number): string {
  if (!Number.isFinite(percent)) return '0'
  const rounded = decRound(parseDecimal(percent), 2)
  const abs = rounded.coeff < 0n ? -rounded.coeff : rounded.coeff
  const str = abs.toString().padStart(rounded.scale + 1, '0')
  const intPart = str.slice(0, str.length - rounded.scale)
  const fracPart = str.slice(str.length - rounded.scale).replace(/0+$/, '')
  return fracPart ? `${intPart}.${fracPart}` : intPart
}

function isValidTierValue(v: number, max: number): boolean {
  if (!Number.isFinite(v) || v < 0 || v > max) return false
  const d = parseDecimal(v)
  const r = decRound(d, 2)
  const [ac, bc] = alignDecimals(d, r)
  return ac === bc
}

/**
 * Loosely normalize tiers for display (drops invalid entries & duplicates, sorts ascending by min_amount).
 */
export function sortAndFilterRechargeBonusTiers(
  tiers?: RechargeBonusTier[] | null,
): RechargeBonusTier[] {
  if (!Array.isArray(tiers) || tiers.length === 0) return []
  const seen = new Set<string>()
  const out: RechargeBonusTier[] = []
  for (const tier of tiers) {
    if (!tier || typeof tier.min_amount !== 'number' || typeof tier.bonus_percent !== 'number') continue
    if (!isValidTierValue(tier.min_amount, Number.MAX_VALUE)) continue
    if (!isValidTierValue(tier.bonus_percent, MAX_RECHARGE_BONUS_PERCENT)) continue
    const key = tier.min_amount.toFixed(2)
    if (seen.has(key)) continue
    seen.add(key)
    out.push({ min_amount: tier.min_amount, bonus_percent: tier.bonus_percent })
  }
  out.sort((a, b) => a.min_amount - b.min_amount)
  return out
}

export function matchRechargeBonusTier(
  tiers: RechargeBonusTier[] | null | undefined,
  paymentAmount: number,
): RechargeBonusTier | null {
  if (!Number.isFinite(paymentAmount) || paymentAmount <= 0) return null
  const sorted = sortAndFilterRechargeBonusTiers(tiers)
  let matched: RechargeBonusTier | null = null
  for (const tier of sorted) {
    if (paymentAmount + AMOUNT_EPSILON < tier.min_amount) break
    matched = tier
  }
  return matched
}

export function calculateCreditedBalance(paymentAmount: number, multiplier: number): number {
  if (!Number.isFinite(paymentAmount) || paymentAmount <= 0) return 0
  const m = normalizeBalanceRechargeMultiplier(multiplier)
  return decToNumber(decRound(decMul(parseDecimal(paymentAmount), parseDecimal(m)), 2))
}

export function calculateRechargeBonus(baseCredited: number, bonusPercent: number): number {
  if (!Number.isFinite(baseCredited) || baseCredited <= 0 || !Number.isFinite(bonusPercent) || bonusPercent <= 0) {
    return 0
  }
  const prod = decMul(parseDecimal(baseCredited), parseDecimal(bonusPercent))
  const div100: DecimalValue = { coeff: prod.coeff, scale: prod.scale + 2 }
  return decToNumber(decRound(div100, 2))
}

export function calculateDiscountedPayBase(
  paymentAmount: number,
  discountPercent: number,
  currency?: string | null,
): number {
  if (!Number.isFinite(paymentAmount) || paymentAmount <= 0) return 0
  const digits = currencyMaxFractionDigits(currency)
  const factor = decSub({ coeff: 100n, scale: 0 }, parseDecimal(discountPercent))
  const prod = decMul(parseDecimal(paymentAmount), factor)
  const div100: DecimalValue = { coeff: prod.coeff, scale: prod.scale + 2 }
  return decToNumber(decRound(div100, digits))
}

/**
 * Calculate fee amount rounded up to currency precision (matches backend payment.CalculatePayAmountForCurrency).
 */
export function calculatePaymentFeeAmount(
  baseAmount: number,
  feeRate: number,
  currency?: string | null,
): number {
  if (!Number.isFinite(baseAmount) || baseAmount <= 0 || !Number.isFinite(feeRate) || feeRate <= 0) {
    return 0
  }
  const digits = currencyMaxFractionDigits(currency)
  const prod = decMul(parseDecimal(baseAmount), parseDecimal(feeRate))
  const div100: DecimalValue = { coeff: prod.coeff, scale: prod.scale + 2 }
  return decToNumber(decRoundUp(div100, digits))
}

export function calculatePaymentTotalAmount(
  baseAmount: number,
  feeRate: number,
  currency?: string | null,
): number {
  if (!Number.isFinite(baseAmount) || baseAmount <= 0) return 0
  const digits = currencyMaxFractionDigits(currency)
  const baseDec = parseDecimal(baseAmount)
  if (!Number.isFinite(feeRate) || feeRate <= 0) {
    return decToNumber(decRound(baseDec, digits))
  }
  const fee = calculatePaymentFeeAmount(baseAmount, feeRate, currency)
  return decToNumber(decRound(decAdd(baseDec, parseDecimal(fee)), digits))
}

/**
 * Convert a USD subscription price into CNY using rateToUSD (1 CNY = rateToUSD USD).
 * Matches backend calculateSubscriptionCNYBase.
 */
export function calculateSubscriptionCNYBase(
  priceUSD: number,
  rateToUSD: number | string | null | undefined,
  currency = 'CNY',
): number | null {
  if (!Number.isFinite(priceUSD) || priceUSD <= 0 || rateToUSD == null) return null
  const rateStr = String(rateToUSD).trim()
  if (!rateStr) return null
  const rateNum = Number(rateStr)
  if (!Number.isFinite(rateNum) || rateNum <= 0) return null
  const digits = currencyMaxFractionDigits(currency)
  return decToNumber(decDivRound(parseDecimal(priceUSD), parseDecimal(rateStr), digits))
}

/**
 * Quote a balance recharge order matching backend quoteRechargeBonus 1:1.
 */
export function quoteRechargeBonus(options: {
  paymentAmount: number
  multiplier?: number | null
  tiers?: RechargeBonusTier[] | null
  mode?: string | null
  currency?: string | null
}): RechargeBonusQuote {
  const { paymentAmount, multiplier, tiers, currency } = options
  const mode = normalizeRechargeBonusMode(options.mode)
  const normalizedMultiplier = normalizeBalanceRechargeMultiplier(multiplier)
  const base = calculateCreditedBalance(paymentAmount, normalizedMultiplier)
  const quote: RechargeBonusQuote = {
    payBase: Number.isFinite(paymentAmount) && paymentAmount > 0 ? paymentAmount : 0,
    credited: base,
    bonus: 0,
    percent: 0,
    mode,
  }

  const tier = matchRechargeBonusTier(tiers, paymentAmount)
  if (!tier || tier.bonus_percent <= 0) {
    return quote
  }

  if (mode === 'discount') {
    if (tier.bonus_percent >= 100) {
      // Fail-safe for invalid historical tier data
      return quote
    }
    const payBase = calculateDiscountedPayBase(paymentAmount, tier.bonus_percent, currency)
    if (payBase <= 0 || payBase >= paymentAmount) {
      return quote
    }
    const paidCredit = calculateCreditedBalance(payBase, normalizedMultiplier)
    const rawBonus = decToNumber(decRound(decSub(parseDecimal(base), parseDecimal(paidCredit)), 2))
    quote.payBase = payBase
    quote.bonus = rawBonus > 0 ? rawBonus : 0
    quote.percent = tier.bonus_percent
    return quote
  }

  const bonus = calculateRechargeBonus(base, tier.bonus_percent)
  if (bonus <= 0) {
    return quote
  }
  quote.bonus = bonus
  quote.credited = decToNumber(decRound(decAdd(parseDecimal(base), parseDecimal(bonus)), 2))
  quote.percent = tier.bonus_percent
  return quote
}
