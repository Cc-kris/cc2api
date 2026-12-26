import { describe, expect, it } from 'vitest'
import {
  isVideoBillingMode,
  normalizeVideoRateMultiplier,
  resolveIndependentVideoMultiplier,
} from '../modelSquare'

describe('modelSquare video multiplier helpers', () => {
  it('identifies both video and per_second billing modes as video', () => {
    expect(isVideoBillingMode('video')).toBe(true)
    expect(isVideoBillingMode('per_second')).toBe(true)
    expect(isVideoBillingMode('image')).toBe(false)
    expect(isVideoBillingMode('per_request')).toBe(false)
    expect(isVideoBillingMode('token')).toBe(false)
    expect(isVideoBillingMode(undefined)).toBe(false)
  })

  it('clamps negative, missing, and non-finite multipliers to 0', () => {
    expect(normalizeVideoRateMultiplier(0.5)).toBe(0.5)
    expect(normalizeVideoRateMultiplier(0)).toBe(0)
    expect(normalizeVideoRateMultiplier(-2)).toBe(0)
    expect(normalizeVideoRateMultiplier(Number.NaN)).toBe(0)
    expect(normalizeVideoRateMultiplier(Number.POSITIVE_INFINITY)).toBe(0)
    expect(normalizeVideoRateMultiplier(undefined)).toBe(0)
    expect(normalizeVideoRateMultiplier(null)).toBe(0)
  })

  it('resolves independent video multiplier for non-Seedance platforms only', () => {
    expect(resolveIndependentVideoMultiplier('grok', true, 0.5)).toBe(0.5)
    expect(resolveIndependentVideoMultiplier('grok', true, 0)).toBe(0)
    expect(resolveIndependentVideoMultiplier('grok', true, -2)).toBe(0)
    expect(resolveIndependentVideoMultiplier('grok', true, undefined)).toBeNull()
    expect(resolveIndependentVideoMultiplier('grok', true, Number.NaN)).toBeNull()
    expect(resolveIndependentVideoMultiplier('grok', true, Number.POSITIVE_INFINITY)).toBeNull()
    expect(resolveIndependentVideoMultiplier('grok', true, Number.NEGATIVE_INFINITY)).toBeNull()
    expect(resolveIndependentVideoMultiplier('grok', false, 0.5)).toBeNull()
    expect(resolveIndependentVideoMultiplier('grok', undefined, 0.5)).toBeNull()
    expect(resolveIndependentVideoMultiplier('seedace', true, 0.5)).toBeNull()
    expect(resolveIndependentVideoMultiplier('seedace', true, 0)).toBeNull()
    expect(resolveIndependentVideoMultiplier('seedace', true, -1)).toBeNull()
  })
})
