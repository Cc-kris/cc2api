/**
 * Shared finite non-negative numeric validation for API key quota and rate limit inputs.
 * Empty/null/undefined and 0 are valid and preserve the existing 0 = unlimited semantics.
 */

export type APIKeyNumericField = 'quota' | 'rate_limit_5h' | 'rate_limit_1d' | 'rate_limit_7d'

export interface ParsedAPIKeyLimit {
  valid: boolean
  value: number
}

export interface APIKeyLimitValidationInput {
  quota?: unknown
  enableRateLimit?: boolean
  rateLimit5h?: unknown
  rateLimit1d?: unknown
  rateLimit7d?: unknown
}

export interface APIKeyLimitValidationResult {
  valid: boolean
  invalidField?: APIKeyNumericField
  quota: number
  rateLimitData: {
    rate_limit_5h: number
    rate_limit_1d: number
    rate_limit_7d: number
  }
}

export function parseAPIKeyLimit(raw: unknown): ParsedAPIKeyLimit {
  if (raw === null || raw === undefined) {
    return { valid: true, value: 0 }
  }
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    if (trimmed === '') {
      return { valid: true, value: 0 }
    }
    const parsed = Number(trimmed)
    if (!Number.isFinite(parsed) || parsed < 0) {
      return { valid: false, value: 0 }
    }
    return { valid: true, value: parsed }
  }
  if (typeof raw === 'number') {
    if (!Number.isFinite(raw) || raw < 0) {
      return { valid: false, value: 0 }
    }
    return { valid: true, value: raw }
  }
  return { valid: false, value: 0 }
}

export function validateAPIKeyLimits(input: APIKeyLimitValidationInput): APIKeyLimitValidationResult {
  const quota = parseAPIKeyLimit(input.quota)
  if (!quota.valid) {
    return {
      valid: false,
      invalidField: 'quota',
      quota: 0,
      rateLimitData: { rate_limit_5h: 0, rate_limit_1d: 0, rate_limit_7d: 0 }
    }
  }

  if (!input.enableRateLimit) {
    return {
      valid: true,
      quota: quota.value,
      rateLimitData: { rate_limit_5h: 0, rate_limit_1d: 0, rate_limit_7d: 0 }
    }
  }

  const rateLimit5h = parseAPIKeyLimit(input.rateLimit5h)
  if (!rateLimit5h.valid) {
    return {
      valid: false,
      invalidField: 'rate_limit_5h',
      quota: quota.value,
      rateLimitData: { rate_limit_5h: 0, rate_limit_1d: 0, rate_limit_7d: 0 }
    }
  }

  const rateLimit1d = parseAPIKeyLimit(input.rateLimit1d)
  if (!rateLimit1d.valid) {
    return {
      valid: false,
      invalidField: 'rate_limit_1d',
      quota: quota.value,
      rateLimitData: { rate_limit_5h: rateLimit5h.value, rate_limit_1d: 0, rate_limit_7d: 0 }
    }
  }

  const rateLimit7d = parseAPIKeyLimit(input.rateLimit7d)
  if (!rateLimit7d.valid) {
    return {
      valid: false,
      invalidField: 'rate_limit_7d',
      quota: quota.value,
      rateLimitData: {
        rate_limit_5h: rateLimit5h.value,
        rate_limit_1d: rateLimit1d.value,
        rate_limit_7d: 0
      }
    }
  }

  return {
    valid: true,
    quota: quota.value,
    rateLimitData: {
      rate_limit_5h: rateLimit5h.value,
      rate_limit_1d: rateLimit1d.value,
      rate_limit_7d: rateLimit7d.value
    }
  }
}
