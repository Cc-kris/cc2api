import { describe, expect, it } from 'vitest'
import { addMonthsToTimestamp } from '../format'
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
