import { describe, expect, it } from 'vitest'
import { effectiveIntervalPrice, formatMinute, formatScaled } from '../pricing'

describe('formatScaled', () => {
  it.each([
    [0.000003, 1_000_000, '$3'], [0.5, 1, '$0.5'], [5e-8, 1_000_000, '$0.05'],
    [null, 1, '-'], [0, 1, '$0']
  ] as const)('formats %s scaled by %s', (value, scale, expected) => {
    expect(formatScaled(value, scale)).toBe(expected)
  })

  it.each([
    [1e-10, '$1e-10'], [1.25e-10, '$1.25e-10'], [1e21, '$1e+21']
  ] as const)('preserves exponent formatting for %s', (value, expected) => {
    expect(formatScaled(value, 1)).toBe(expected)
    expect(formatScaled(value, 1, 2)).toBe(expected)
  })

  it.each([
    [3, '$3.00'], [0.5, '$0.50'], [0, '$0.00'], [1.2345, '$1.2345']
  ] as const)('pads %s only as needed', (value, expected) => {
    expect(formatScaled(value, 1, 2)).toBe(expected)
  })

  it.each([NaN, Infinity, -Infinity])('rejects non-finite value %s', value => {
    expect(formatScaled(value, 1)).toBe('-')
  })
  it.each([NaN, Infinity, -Infinity])('rejects non-finite scale %s', scale => {
    expect(formatScaled(1, scale)).toBe('-')
  })
  it('rejects a non-finite scaled result and normalizes negative zero', () => {
    expect(formatScaled(Number.MAX_VALUE, 2)).toBe('-')
    expect(formatScaled(-0, 1, 2)).toBe('$0.00')
  })
})

describe('pricing regressions', () => {
  it('keeps explicit zero ahead of interval multiplier', () => {
    expect(effectiveIntervalPrice(0, 3, 2)).toBe(0)
    expect(effectiveIntervalPrice(null, 3, 2)).toBe(6)
  })
  it('derives a price only when both a base and multiplier exist', () => {
    expect(effectiveIntervalPrice(null, 3)).toBeNull()
    expect(effectiveIntervalPrice(undefined, 3, null)).toBeNull()
    expect(effectiveIntervalPrice(null, null, 2)).toBeNull()
    expect(effectiveIntervalPrice(null, 0, 2)).toBe(0)
    expect(effectiveIntervalPrice(3, null)).toBe(3)
  })
  it('keeps minute formatting unchanged', () => {
    expect(formatMinute(0)).toBe('00:00')
    expect(formatMinute(9 * 60 + 7)).toBe('09:07')
  })
})
