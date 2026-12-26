import { describe, expect, it } from 'vitest'

import {
  formatDateTimeLocalInput,
  getBrowserTimeZone,
  parseDateTimeLocalInput
} from '../format'

describe('formatDateTimeLocalInput', () => {
  it('round-trips a minute-precision local timestamp', () => {
    const timestamp = Math.floor(new Date(2026, 7, 30, 7, 24).getTime() / 1000)

    expect(formatDateTimeLocalInput(timestamp)).toBe('2026-08-30T07:24')
    expect(parseDateTimeLocalInput('2026-08-30T07:24')).toBe(timestamp)
  })
})

describe('parseDateTimeLocalInput', () => {
  it('uses local date components and rejects timezone-bearing values', () => {
    const expected = Math.floor(new Date(2026, 7, 30, 7, 24, 10).getTime() / 1000)

    expect(parseDateTimeLocalInput('2026-08-30T07:24:10')).toBe(expected)
    expect(parseDateTimeLocalInput('2026-08-30T07:24:10+08:00')).toBeNull()
    expect(parseDateTimeLocalInput('2026-08-30T07:24:10Z')).toBeNull()
  })

  it('rejects empty, malformed, and overflowing calendar values', () => {
    expect(parseDateTimeLocalInput('')).toBeNull()
    expect(parseDateTimeLocalInput('2026-08-30 07:24')).toBeNull()
    expect(parseDateTimeLocalInput('2026-02-30T10:00')).toBeNull()
    expect(parseDateTimeLocalInput('2026-02-30T07:24')).toBeNull()
    expect(parseDateTimeLocalInput('2026-08-30T24:00')).toBeNull()
    expect(parseDateTimeLocalInput('2026-08-30T07:60')).toBeNull()
    expect(parseDateTimeLocalInput('2026-13-01T10:00')).toBeNull()
  })

  it('accepts optional seconds and fractional seconds', () => {
    const expected = Math.floor(new Date(2026, 7, 30, 7, 24, 10, 120).getTime() / 1000)

    expect(parseDateTimeLocalInput('2026-08-30T07:24:10.12')).toBe(expected)
  })

  it('interprets local datetime consistently across Asia/Shanghai and America/New_York', () => {
    const originalTz = process.env.TZ
    try {
      process.env.TZ = 'Asia/Shanghai'
      const shanghaiTs = parseDateTimeLocalInput('2026-08-30T10:00')
      expect(shanghaiTs).toBe(Date.UTC(2026, 7, 30, 2, 0) / 1000)

      process.env.TZ = 'America/New_York'
      const nyTs = parseDateTimeLocalInput('2026-08-30T10:00')
      // August is EDT (UTC-4)
      expect(nyTs).toBe(Date.UTC(2026, 7, 30, 14, 0) / 1000)
    } finally {
      if (originalTz === undefined) delete process.env.TZ
      else process.env.TZ = originalTz
    }
  })
})

describe('getBrowserTimeZone', () => {
  it('returns a timezone identifier or the UTC fallback', () => {
    expect(getBrowserTimeZone()).toBeTruthy()
  })
})
