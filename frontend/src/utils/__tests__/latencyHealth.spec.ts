import { describe, expect, it } from 'vitest'

import { formatCost } from '../format'
import { formatUsageOutputRate } from '../latencyHealth'

describe('formatUsageOutputRate', () => {
  const row = {
    output_tokens: 1000,
    duration_ms: 20_000,
    image_count: 0,
    image_output_tokens: 0,
    billing_mode: 'token',
  }

  it.each(['sync', 'stream', 'ws_v2', 'cyber', undefined] as const)(
    'uses total duration for %s requests',
    (request_type) => {
      expect(formatUsageOutputRate({ ...row, request_type })).toBe('50.0 tok/s')
    }
  )

  it('rounds to one decimal place', () => {
    expect(formatUsageOutputRate({ ...row, output_tokens: 101, duration_ms: 3000 })).toBe('33.7 tok/s')
  })

  it.each([null, undefined, 0, -1, Number.NaN, Number.POSITIVE_INFINITY])(
    'does not invent a rate for duration %s',
    (duration_ms) => {
      expect(formatUsageOutputRate({ ...row, duration_ms })).toBe('—')
    }
  )

  it.each([null, undefined, 0, -1, Number.NaN, Number.POSITIVE_INFINITY])(
    'does not invent a rate for output %s',
    (output_tokens) => {
      expect(formatUsageOutputRate({ ...row, output_tokens })).toBe('—')
    }
  )

  it.each([
    { image_count: 1 },
    { image_output_tokens: 100 },
    { billing_mode: 'image' },
    { request_type: 'live' },
    { request_type: 'unknown' },
    { request_type: 'cyber_blocked' },
  ])('omits non-text or unknown request rates: %j', (fields) => {
    expect(formatUsageOutputRate({ ...row, ...fields })).toBe('—')
  })
})

describe('formatCost', () => {
  it('defaults to 8 decimal places', () => {
    expect(formatCost(0.00000001)).toBe('0.00000001')
    expect(formatCost(0.12)).toBe('0.12000000')
    expect(formatCost(1.5, 4)).toBe('1.5000')
  })

  it.each([null, undefined, Number.NaN, Number.POSITIVE_INFINITY, -0])(
    'safely formats %s as zero',
    (value) => {
      expect(formatCost(value)).toBe('0.00000000')
    }
  )
})
