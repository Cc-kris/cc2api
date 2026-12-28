import type { BillingMode, PricingInterval, TimePricingConfig } from '@/api/admin/channels'

export interface IntervalFormEntry {
  min_tokens: number
  max_tokens: number | null
  tier_label: string
  input_multiplier?: number | string | null
  output_multiplier?: number | string | null
  cache_write_multiplier?: number | string | null
  cache_read_multiplier?: number | string | null
  input_price: number | string | null
  output_price: number | string | null
  cache_write_price: number | string | null
  cache_write_1h_price?: number | string | null
  cache_read_price: number | string | null
  per_request_price: number | string | null
  sort_order: number
}

export interface PricingFormEntry {
  models: string[]
  billing_mode: BillingMode
  input_price: number | string | null
  output_price: number | string | null
  cache_write_price: number | string | null
  cache_write_1h_price?: number | string | null
  cache_read_price: number | string | null
  image_input_price?: number | string | null
  image_output_price: number | string | null
  per_request_price: number | string | null
	intervals: IntervalFormEntry[]
	time_pricing?: TimePricingConfig | null
	fast_multiplier?: number | string | null
	flex_multiplier?: number | string | null
	reasoning_effort_multipliers?: ReasoningEffortMultiplierInput | null
}

// 价格转换：后端存 per-token，前端显示 per-MTok ($/1M tokens)
const MTOK = 1_000_000

export function toNullableNumber(val: number | string | null | undefined): number | null {
  if (val === null || val === undefined || val === '') return null
  const num = Number(val)
  return isNaN(num) ? null : num
}

/** 前端显示值($/MTok) → 后端存储值(per-token) */
export function mTokToPerToken(val: number | string | null | undefined): number | null {
  const num = toNullableNumber(val)
  return num === null ? null : parseFloat((num / MTOK).toPrecision(10))
}

/** 后端存储值(per-token) → 前端显示值($/MTok) */
export function perTokenToMTok(val: number | null | undefined): number | null {
  if (val === null || val === undefined) return null
  // toPrecision(10) 消除 IEEE 754 浮点乘法精度误差，如 5e-8 * 1e6 = 0.04999...96 → 0.05
  return parseFloat((val * MTOK).toPrecision(10))
}

export function apiIntervalsToForm(intervals: PricingInterval[]): IntervalFormEntry[] {
  return (intervals || []).map(iv => ({
    min_tokens: iv.min_tokens,
    max_tokens: iv.max_tokens,
    tier_label: iv.tier_label || '',
    input_multiplier: iv.input_multiplier ?? null,
    output_multiplier: iv.output_multiplier ?? null,
    cache_write_multiplier: iv.cache_write_multiplier ?? null,
    cache_read_multiplier: iv.cache_read_multiplier ?? null,
    input_price: perTokenToMTok(iv.input_price),
    output_price: perTokenToMTok(iv.output_price),
    cache_write_price: perTokenToMTok(iv.cache_write_price),
    cache_write_1h_price: perTokenToMTok(iv.cache_write_1h_price),
    cache_read_price: perTokenToMTok(iv.cache_read_price),
    per_request_price: iv.per_request_price,
    sort_order: iv.sort_order
  }))
}

export function formIntervalsToAPI(intervals: IntervalFormEntry[]): PricingInterval[] {
  return (intervals || []).map(iv => ({
    min_tokens: iv.min_tokens,
    max_tokens: iv.max_tokens,
    tier_label: iv.tier_label,
    input_multiplier: toNullableNumber(iv.input_multiplier),
    output_multiplier: toNullableNumber(iv.output_multiplier),
    cache_write_multiplier: toNullableNumber(iv.cache_write_multiplier),
    cache_read_multiplier: toNullableNumber(iv.cache_read_multiplier),
    input_price: mTokToPerToken(iv.input_price),
    output_price: mTokToPerToken(iv.output_price),
    cache_write_price: mTokToPerToken(iv.cache_write_price),
    cache_write_1h_price: mTokToPerToken(iv.cache_write_1h_price),
    cache_read_price: mTokToPerToken(iv.cache_read_price),
    per_request_price: toNullableNumber(iv.per_request_price),
    sort_order: iv.sort_order
  }))
}

// ── 模型模式冲突检测 ──────────────────────────────────────

interface ModelPattern {
  pattern: string
  prefix: string  // lowercase, 通配符去掉尾部 *
  wildcard: boolean
}

function toModelPattern(model: string): ModelPattern {
  const lower = model.toLowerCase()
  const wildcard = lower.endsWith('*')
  return {
    pattern: model,
    prefix: wildcard ? lower.slice(0, -1) : lower,
    wildcard,
  }
}

function patternsConflict(a: ModelPattern, b: ModelPattern): boolean {
  if (!a.wildcard && !b.wildcard) return a.prefix === b.prefix
  if (a.wildcard && !b.wildcard) return b.prefix.startsWith(a.prefix)
  if (!a.wildcard && b.wildcard) return a.prefix.startsWith(b.prefix)
  // 双通配符：任一前缀是另一前缀的前缀即冲突
  return a.prefix.startsWith(b.prefix) || b.prefix.startsWith(a.prefix)
}

/** 检测模型模式列表中的冲突，返回冲突的两个模式名；无冲突返回 null */
export function findModelConflict(models: string[]): [string, string] | null {
  const patterns = models.map(toModelPattern)
  for (let i = 0; i < patterns.length; i++) {
    for (let j = i + 1; j < patterns.length; j++) {
      if (patternsConflict(patterns[i], patterns[j])) {
        return [patterns[i].pattern, patterns[j].pattern]
      }
    }
  }
  return null
}

// ── 区间校验 ──────────────────────────────────────────────

type IntervalField = keyof Pick<IntervalFormEntry,
  'input_multiplier' | 'output_multiplier' | 'cache_write_multiplier' | 'cache_read_multiplier' |
  'input_price' | 'output_price' | 'cache_write_price' | 'cache_write_1h_price' |
  'cache_read_price' | 'per_request_price'>

type IntervalErrorKind = 'negativeMin' | 'invalidMin' | 'invalidMax' | 'maxPositive' |
  'maxGreaterThanMin' | 'invalidMultiplier' | 'invalidPrice' | 'unboundedLast' | 'overlap' | 'gap'

export interface IntervalValidationError {
  key: `admin.channels.intervalValidation.${IntervalErrorKind}`
  params: Record<string, number>
  field?: IntervalField
}

function intervalError(kind: IntervalErrorKind, params: IntervalValidationError['params'], field?: IntervalField): IntervalValidationError {
  const key = `admin.channels.intervalValidation.${kind}` as const
  return field ? { key, params, field } : { key, params }
}

/** Token intervals are (min, max]; named price tiers only validate individual bounds. */
export function validateIntervals(
  intervals: IntervalFormEntry[],
  mode: BillingMode = 'token',
): IntervalValidationError | null {
  if (!intervals?.length) return null

  const sorted = [...intervals].sort((a, b) => a.min_tokens - b.min_tokens)
  for (const [i, interval] of sorted.entries()) {
    const err = validateSingleInterval(interval, i + 1)
    if (err) return err
  }
  return mode === 'token' ? checkIntervalRanges(sorted) : null
}

function validateSingleInterval(iv: IntervalFormEntry, index: number): IntervalValidationError | null {
  if (iv.min_tokens < 0) return intervalError('negativeMin', { index, value: iv.min_tokens })
  if (!Number.isSafeInteger(iv.min_tokens)) return intervalError('invalidMin', { index })
  if (iv.max_tokens != null) {
    if (iv.max_tokens <= 0) return intervalError('maxPositive', { index, value: iv.max_tokens })
    if (!Number.isSafeInteger(iv.max_tokens)) return intervalError('invalidMax', { index })
    if (iv.max_tokens <= iv.min_tokens) {
      return intervalError('maxGreaterThanMin', { index, max: iv.max_tokens, min: iv.min_tokens })
    }
  }
  for (const key of ['input_multiplier', 'output_multiplier', 'cache_write_multiplier', 'cache_read_multiplier'] as const) {
    const value = iv[key]
    if (value == null || value === '') continue
    const number = Number(value)
    // Count decimal places after expanding scientific notation, without rounding.
    const [mantissa, exponent = '0'] = String(number).toLowerCase().split('e')
    const places = Math.max(0, (mantissa.split('.')[1]?.length ?? 0) - Number(exponent))
    if (!Number.isFinite(number) || number <= 0 || number > 999999.999999 || places > 6) {
      return intervalError('invalidMultiplier', { index }, key)
    }
  }
  for (const key of ['input_price', 'output_price', 'cache_write_price', 'cache_write_1h_price', 'cache_read_price', 'per_request_price'] as const) {
    const value = iv[key]
    if (value == null || value === '') continue
    const price = Number(value)
    if (!Number.isFinite(price) || price < 0) return intervalError('invalidPrice', { index }, key)
  }
  return null
}

function checkIntervalRanges(sorted: IntervalFormEntry[]): IntervalValidationError | null {
  for (const [i, interval] of sorted.entries()) {
    if (interval.max_tokens == null && i < sorted.length - 1) {
      return intervalError('unboundedLast', { index: i + 1 })
    }
    if (i === 0) continue
    // A preceding unbounded interval has already returned unboundedLast.
    const previousMax = sorted[i - 1].max_tokens
    const currentMin = interval.min_tokens
    if (previousMax == null || previousMax === currentMin) continue
    const params = { previousIndex: i, currentIndex: i + 1, previousMax, currentMin }
    return intervalError(previousMax > currentMin ? 'overlap' : 'gap', params)
  }
  return null
}

/** 平台对应的模型 tag 样式（背景+文字） */
export function getPlatformTagClass(platform: string): string {
  switch (platform) {
    case 'anthropic': return 'bg-orange-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-400'
    case 'openai': return 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-400'
    case 'gemini': return 'bg-blue-100 text-blue-700 dark:bg-blue-900/30 dark:text-blue-400'
    case 'antigravity': return 'bg-purple-100 text-purple-700 dark:bg-purple-900/30 dark:text-purple-400'
    case 'minimax': return 'bg-rose-100 text-rose-700 dark:bg-rose-900/30 dark:text-rose-400'
    case 'command_code': return 'bg-amber-100 text-amber-800 dark:bg-amber-900/30 dark:text-amber-400'
    case 'cline': return 'bg-lime-100 text-lime-800 dark:bg-lime-900/30 dark:text-lime-400'
    case 'typesafe': return 'bg-fuchsia-100 text-fuchsia-700 dark:bg-fuchsia-900/30 dark:text-fuchsia-400'
    case 'opencode_go': return 'bg-pink-100 text-pink-700 dark:bg-pink-900/30 dark:text-pink-400'
    default: return 'bg-gray-100 text-gray-700 dark:bg-gray-900/30 dark:text-gray-400'
  }
}

/** 平台对应的模型文字色（仅 text-*，用于 input/text 场景）— 与 getPlatformTagClass 同色系 */
export function getPlatformTextClass(platform: string): string {
  switch (platform) {
    case 'anthropic': return 'text-orange-700 dark:text-orange-400'
    case 'openai': return 'text-emerald-700 dark:text-emerald-400'
    case 'gemini': return 'text-blue-700 dark:text-blue-400'
    case 'antigravity': return 'text-purple-700 dark:text-purple-400'
    case 'minimax': return 'text-rose-700 dark:text-rose-400'
    case 'command_code': return 'text-amber-700 dark:text-amber-400'
    case 'cline': return 'text-lime-700 dark:text-lime-400'
    case 'typesafe': return 'text-fuchsia-700 dark:text-fuchsia-400'
    case 'opencode_go': return 'text-pink-700 dark:text-pink-400'
    default: return ''
  }
}

// ── 推理强度计费倍率（渠道定价） ─────────────────────────

export const REASONING_EFFORT_KEYS = ['low', 'medium', 'high', 'xhigh', 'max'] as const
export type ReasoningEffortKey = (typeof REASONING_EFFORT_KEYS)[number]
export type ReasoningEffortMultiplierInput = Partial<Record<ReasoningEffortKey, number | string | null>>

/** 输入为正的有限数字（空串视为未填）。 */
export function isValidReasoningEffortMultiplier(val: number | string | null | undefined): boolean {
  if (val === null || val === undefined || val === '') return true
  const num = Number(val)
  return Number.isFinite(num) && num > 0
}

/** 空值省略该键；全部为空时返回 null（后端视为未配置，倍率为 1）。 */
export function formReasoningEffortToAPI(
  input: ReasoningEffortMultiplierInput | null | undefined
): Partial<Record<ReasoningEffortKey, number>> | null {
  const out: Partial<Record<ReasoningEffortKey, number>> = {}
  for (const key of REASONING_EFFORT_KEYS) {
    const val = input?.[key]
    if (val === null || val === undefined || val === '') continue
    out[key] = Number(val)
  }
  return Object.keys(out).length > 0 ? out : null
}
