import { describe, it, expect } from 'vitest'
import { parseAPIKeyLimit, validateAPIKeyLimits } from '../apiKeyValidation'

describe('apiKeyValidation', () => {
  it('accepts empty, null, undefined, 0, and finite non-negative numbers', () => {
    expect(parseAPIKeyLimit(null)).toEqual({ valid: true, value: 0 })
    expect(parseAPIKeyLimit(undefined)).toEqual({ valid: true, value: 0 })
    expect(parseAPIKeyLimit('')).toEqual({ valid: true, value: 0 })
    expect(parseAPIKeyLimit('   ')).toEqual({ valid: true, value: 0 })
    expect(parseAPIKeyLimit(0)).toEqual({ valid: true, value: 0 })
    expect(parseAPIKeyLimit('0')).toEqual({ valid: true, value: 0 })
    expect(parseAPIKeyLimit(12.5)).toEqual({ valid: true, value: 12.5 })
    expect(parseAPIKeyLimit('25.75')).toEqual({ valid: true, value: 25.75 })
  })

  it('rejects negative, NaN, Infinity, and non-numeric values', () => {
    for (const invalid of [-1, -0.01, Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY, '-5', 'NaN', 'Infinity', 'abc', true]) {
      expect(parseAPIKeyLimit(invalid).valid).toBe(false)
    }
  })

  it('preserves 0 as unlimited while rejecting invalid quota or rate limits', () => {
    const validZero = validateAPIKeyLimits({
      quota: 0,
      enableRateLimit: true,
      rateLimit5h: 0,
      rateLimit1d: '',
      rateLimit7d: null
    })
    expect(validZero).toEqual({
      valid: true,
      quota: 0,
      rateLimitData: { rate_limit_5h: 0, rate_limit_1d: 0, rate_limit_7d: 0 }
    })

    const negativeQuota = validateAPIKeyLimits({ quota: -1, enableRateLimit: false })
    expect(negativeQuota.valid).toBe(false)
    expect(negativeQuota.invalidField).toBe('quota')

    const nanRate5h = validateAPIKeyLimits({
      quota: 10,
      enableRateLimit: true,
      rateLimit5h: Number.NaN,
      rateLimit1d: 5,
      rateLimit7d: 20
    })
    expect(nanRate5h.valid).toBe(false)
    expect(nanRate5h.invalidField).toBe('rate_limit_5h')

    const infRate1d = validateAPIKeyLimits({
      quota: 10,
      enableRateLimit: true,
      rateLimit5h: 5,
      rateLimit1d: Number.POSITIVE_INFINITY,
      rateLimit7d: 20
    })
    expect(infRate1d.valid).toBe(false)
    expect(infRate1d.invalidField).toBe('rate_limit_1d')

    const negativeRate7d = validateAPIKeyLimits({
      quota: 10,
      enableRateLimit: true,
      rateLimit5h: 5,
      rateLimit1d: 10,
      rateLimit7d: -0.5
    })
    expect(negativeRate7d.valid).toBe(false)
    expect(negativeRate7d.invalidField).toBe('rate_limit_7d')
  })

  it('ignores rate limit fields and resets them to 0 when enableRateLimit is false', () => {
    const res = validateAPIKeyLimits({
      quota: 5,
      enableRateLimit: false,
      rateLimit5h: -1,
      rateLimit1d: Number.NaN,
      rateLimit7d: Number.POSITIVE_INFINITY
    })
    expect(res).toEqual({
      valid: true,
      quota: 5,
      rateLimitData: { rate_limit_5h: 0, rate_limit_1d: 0, rate_limit_7d: 0 }
    })
  })
})
