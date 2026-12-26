import { describe, expect, it } from 'vitest'
import {
  formatPeakMultiplier,
  isWithinPeakWindow,
  peakRateWindow,
} from '../peak-rate'

describe('peakRateWindow (V09-R07 / AC17)', () => {
  const base = { peak_rate_enabled: true, peak_start: '14:00', peak_end: '18:00', peak_rate_multiplier: 1.5 }

  it('returns the window when enabled with a valid range and multiplier > 1', () => {
    expect(peakRateWindow(base)).toEqual({ start: '14:00', end: '18:00', multiplier: 1.5 })
  })

  it('returns null when the feature is off or absent', () => {
    expect(peakRateWindow(null)).toBeNull()
    expect(peakRateWindow(undefined)).toBeNull()
    expect(peakRateWindow({ ...base, peak_rate_enabled: false })).toBeNull()
    expect(peakRateWindow({ peak_start: '14:00', peak_end: '18:00', peak_rate_multiplier: 1.5 })).toBeNull()
  })

  it('rejects malformed or degenerate ranges', () => {
    expect(peakRateWindow({ ...base, peak_start: '' })).toBeNull()
    expect(peakRateWindow({ ...base, peak_start: '24:00' })).toBeNull()
    expect(peakRateWindow({ ...base, peak_end: '8:5' })).toBeNull()
    expect(peakRateWindow({ ...base, peak_end: '14:00' })).toBeNull()
  })

  it('hides a multiplier of 1 or less and non-finite values', () => {
    expect(peakRateWindow({ ...base, peak_rate_multiplier: 1 })).toBeNull()
    expect(peakRateWindow({ ...base, peak_rate_multiplier: 0.5 })).toBeNull()
    expect(peakRateWindow({ ...base, peak_rate_multiplier: Number.NaN })).toBeNull()
    expect(peakRateWindow({ ...base, peak_rate_multiplier: undefined })).toBeNull()
  })
})

describe('formatPeakMultiplier', () => {
  it('keeps meaningful decimals and drops trailing zeros', () => {
    expect(formatPeakMultiplier(1.5)).toBe('1.5')
    expect(formatPeakMultiplier(2)).toBe('2')
    expect(formatPeakMultiplier(1.25)).toBe('1.25')
    expect(formatPeakMultiplier(Number.NaN)).toBe('')
  })
})

describe('isWithinPeakWindow', () => {
  const window = { start: '14:00', end: '18:00', multiplier: 1.5 }

  it('is inclusive of the start and exclusive of the end', () => {
    expect(isWithinPeakWindow(window, new Date(2026, 0, 1, 13, 59))).toBe(false)
    expect(isWithinPeakWindow(window, new Date(2026, 0, 1, 14, 0))).toBe(true)
    expect(isWithinPeakWindow(window, new Date(2026, 0, 1, 17, 59))).toBe(true)
    expect(isWithinPeakWindow(window, new Date(2026, 0, 1, 18, 0))).toBe(false)
  })

  it('is false without a window', () => {
    expect(isWithinPeakWindow(null)).toBe(false)
  })

  it('does not wrap across midnight on its own', () => {
    // A reversed range is rejected by the backend; the display helper must not
    // silently treat 22:00–02:00 as a cross-day window.
    expect(isWithinPeakWindow({ start: '22:00', end: '02:00', multiplier: 2 }, new Date(2026, 0, 1, 23, 0))).toBe(false)
  })
})