export const schedulerWeightNames = ['priority', 'load', 'queue', 'error_rate', 'ttft', 'reset', 'previous_response', 'session_sticky', 'upstream_cost'] as const
export const schedulerOverrideKeys = ['openai_advanced_scheduler_lb_top_k', ...schedulerWeightNames.map(name => `openai_advanced_scheduler_weight_${name}`)] as const
export interface OpenAISchedulerSettings {
  openai_advanced_scheduler_sticky_weighted_enabled?: boolean
  openai_advanced_scheduler_subscription_priority_enabled?: boolean
  openai_low_upstream_rate_priority_enabled?: boolean
  /** null means OAuth accounts fall back to their individual account billing rate multipliers. */
  openai_oauth_scheduling_rate_multiplier?: number | null
  openai_advanced_scheduler_lb_top_k?: string
  openai_advanced_scheduler_weight_priority?: string
  openai_advanced_scheduler_weight_load?: string
  openai_advanced_scheduler_weight_queue?: string
  openai_advanced_scheduler_weight_error_rate?: string
  openai_advanced_scheduler_weight_ttft?: string
  openai_advanced_scheduler_weight_reset?: string
  openai_advanced_scheduler_weight_previous_response?: string
  openai_advanced_scheduler_weight_session_sticky?: string
  openai_advanced_scheduler_weight_upstream_cost?: string
}
export const defaultOAuthSchedulingRateMultiplier = 1
export const defaultSchedulerOverrides = () => Object.fromEntries(schedulerOverrideKeys.map(key => [key, ''])) as Record<string, string>
export function oauthSchedulingRateMultiplierValid(raw: string | number | null | undefined): boolean {
  if (raw === null || raw === undefined) return true
  const text = String(raw).trim()
  if (!text) return true
  const n = Number(text)
  return Number.isFinite(n) && n >= 0
}
export function parseOAuthSchedulingRateMultiplier(raw: string | number | null | undefined): number | null {
  if (raw === null || raw === undefined) return null
  const text = String(raw).trim()
  if (!text) return null
  const n = Number(text)
  if (!Number.isFinite(n) || n < 0) return null
  return n === 0 ? 0 : n
}
export function formatOAuthSchedulingRateMultiplier(value: number | null | undefined): string {
  if (value === null) return ''
  if (typeof value === 'number' && Number.isFinite(value) && value >= 0) {
    return String(value)
  }
  return String(defaultOAuthSchedulingRateMultiplier)
}
export function normalizeSchedulerOverrides(
  values: Record<string, string | number | null | undefined>,
): Record<string, string> {
  return Object.fromEntries(
    schedulerOverrideKeys.map(key => {
      const value = values[key]
      return [key, value === null || value === undefined ? '' : String(value).trim()]
    }),
  )
}
export function schedulerOverrideKeyValid(
  key: (typeof schedulerOverrideKeys)[number],
  value: string | number | null | undefined,
): boolean {
  const raw = value === null || value === undefined ? '' : String(value).trim()
  if (!raw) return true
  const n = Number(raw)
  return Number.isFinite(n) && n >= 0 && (key !== 'openai_advanced_scheduler_lb_top_k' || (Number.isInteger(n) && n >= 1 && n <= 100))
}
export function schedulerOverridesValid(
  values: Record<string, string | number | null | undefined>,
): boolean {
  return schedulerOverrideKeys.every(key => schedulerOverrideKeyValid(key, values[key]))
}
