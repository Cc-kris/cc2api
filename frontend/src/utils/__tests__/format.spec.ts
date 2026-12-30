import { describe, expect, it } from 'vitest'
import { addMonthsToTimestamp, formatCostFixed } from '../format'
import { formatMultiplier } from '../formatters'

describe('addMonthsToTimestamp', () => {
  it('clamps January 31 + 1 month to February 28 in a non-leap year', () => {
    const now = new Date(2025, 0, 31, 10, 15, 45, 500)
    const expected = Math.floor(new Date(2025, 1, 28, 10, 15, 0, 0).getTime() / 1000)
    expect(addMonthsToTimestamp(1, now)).toBe(expected)
  })

  it('clamps January 31 + 1 month to February 29 in a leap year', () => {
    const now = new Date(2024, 0, 31, 8, 30, 12, 250)
    const expected = Math.floor(new Date(2024, 1, 29, 8, 30, 0, 0).getTime() / 1000)
    expect(addMonthsToTimestamp(1, now)).toBe(expected)
  })

  it('clamps across year boundary from November 30 + 3 months to February 28', () => {
    const now = new Date(2025, 10, 30, 23, 59, 59, 999)
    const expected = Math.floor(new Date(2026, 1, 28, 23, 59, 0, 0).getTime() / 1000)
    expect(addMonthsToTimestamp(3, now)).toBe(expected)
  })

  it('clamps leap day + 12 months to February 28 of the next year', () => {
    const now = new Date(2024, 1, 29, 12, 0, 30, 0)
    const expected = Math.floor(new Date(2025, 1, 28, 12, 0, 0, 0).getTime() / 1000)
    expect(addMonthsToTimestamp(12, now)).toBe(expected)
  })

  it('keeps end-of-month clamping consistent for 31st to 30-day months', () => {
    const now = new Date(2025, 2, 31, 9, 45, 10, 0)
    const expected = Math.floor(new Date(2025, 3, 30, 9, 45, 0, 0).getTime() / 1000)
    expect(addMonthsToTimestamp(1, now)).toBe(expected)
  })
})

describe('formatMultiplier', () => {
  it('keeps significant decimals up to 4 places while padding to at least 2', () => {
    expect(formatMultiplier(0.035)).toBe('0.035')
    expect(formatMultiplier(0.125)).toBe('0.125')
    expect(formatMultiplier(0.0625)).toBe('0.0625')
    expect(formatMultiplier(0.3)).toBe('0.30')
    expect(formatMultiplier(1)).toBe('1.00')
    expect(formatMultiplier(0.001)).toBe('0.001')
    expect(formatMultiplier(0.0001)).toBe('0.0001')
    expect(formatMultiplier(0.00005)).toBe('0.000050')
  })
})

describe('formatCostFixed', () => {
  it('falls back to 0 for null, undefined, NaN, and non-finite numbers', () => {
    expect(formatCostFixed(undefined)).toBe('0.0000')
    expect(formatCostFixed(null)).toBe('0.0000')
    expect(formatCostFixed(NaN)).toBe('0.0000')
    expect(formatCostFixed(Infinity)).toBe('0.0000')
    expect(formatCostFixed(-Infinity)).toBe('0.0000')
    expect(formatCostFixed(-0)).toBe('0.0000')
    expect(formatCostFixed(undefined, 2)).toBe('0.00')
  })

  it('formats finite numbers with fixed fraction digits', () => {
    expect(formatCostFixed(1.23456)).toBe('1.2346')
    expect(formatCostFixed(1.23456, 2)).toBe('1.23')
    expect(formatCostFixed(0.5, 4)).toBe('0.5000')
  })
})
