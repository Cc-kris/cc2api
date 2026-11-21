export interface OpenAIAPIKeyHealthBreakerSettings {
  enabled: boolean
  window_minutes: number
  failure_threshold: number
  cooldown_minutes: number
}

export const openAIAPIKeyHealthBreakerRanges = {
  window_minutes: { min: 1, max: 60 },
  failure_threshold: { min: 1, max: 10000 },
  cooldown_minutes: { min: 1, max: 60 },
} as const

export function defaultOpenAIAPIKeyHealthBreakerSettings(): OpenAIAPIKeyHealthBreakerSettings {
  return { enabled: false, window_minutes: 2, failure_threshold: 10, cooldown_minutes: 5 }
}

function isIntegerInRange(value: unknown, min: number, max: number): value is number {
  return typeof value === 'number' && Number.isInteger(value) && value >= min && value <= max
}

/**
 * Converts the server value into form state. An absent or non-object value yields the defaults.
 * Each field falls back to its default independently when it is missing or has the wrong type.
 */
export function normalizeOpenAIAPIKeyHealthBreakerSettings(raw: unknown): OpenAIAPIKeyHealthBreakerSettings {
  const defaults = defaultOpenAIAPIKeyHealthBreakerSettings()
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return defaults
  const r = raw as Record<string, unknown>
  const pick = (key: keyof typeof openAIAPIKeyHealthBreakerRanges): number => {
    const range = openAIAPIKeyHealthBreakerRanges[key]
    return isIntegerInRange(r[key], range.min, range.max) ? (r[key] as number) : defaults[key]
  }
  return {
    enabled: typeof r.enabled === 'boolean' ? r.enabled : defaults.enabled,
    window_minutes: pick('window_minutes'),
    failure_threshold: pick('failure_threshold'),
    cooldown_minutes: pick('cooldown_minutes'),
  }
}

export type OpenAIAPIKeyHealthBreakerField = keyof typeof openAIAPIKeyHealthBreakerRanges

/** Returns the numeric fields whose values fall outside their integer range. */
export function invalidOpenAIAPIKeyHealthBreakerFields(s: OpenAIAPIKeyHealthBreakerSettings): OpenAIAPIKeyHealthBreakerField[] {
  return (Object.keys(openAIAPIKeyHealthBreakerRanges) as OpenAIAPIKeyHealthBreakerField[]).filter(key => {
    const range = openAIAPIKeyHealthBreakerRanges[key]
    return !isIntegerInRange(s[key], range.min, range.max)
  })
}

export function openAIAPIKeyHealthBreakerSettingsValid(s: OpenAIAPIKeyHealthBreakerSettings): boolean {
  return typeof s.enabled === 'boolean' && invalidOpenAIAPIKeyHealthBreakerFields(s).length === 0
}
