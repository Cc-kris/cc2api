import { describe, expect, it } from 'vitest'
import { validateIntervals, type IntervalFormEntry } from '../types'

function makeInterval(over: Partial<IntervalFormEntry>): IntervalFormEntry {
  return {
    min_tokens: 0,
    max_tokens: null,
    tier_label: '',
    input_price: null,
    output_price: null,
    cache_write_price: null,
    cache_read_price: null,
    per_request_price: null,
    sort_order: 0,
    ...over,
  }
}

describe('validateIntervals', () => {
  describe('token mode', () => {
    it('rejects unbounded interval that is not last', () => {
      const intervals: IntervalFormEntry[] = [
        makeInterval({ min_tokens: 0, max_tokens: null, input_price: 1, output_price: 1 }),
        makeInterval({ min_tokens: 200000, max_tokens: 500000, input_price: 2, output_price: 2 }),
      ]
      expect(validateIntervals(intervals, 'token')).toEqual({ key: 'admin.channels.intervalValidation.unboundedLast', params: { index: 1 } })
    })

    it('accepts unbounded interval at the end', () => {
      const intervals: IntervalFormEntry[] = [
        makeInterval({ min_tokens: 0, max_tokens: 200000, input_price: 1, output_price: 1 }),
        makeInterval({ min_tokens: 200000, max_tokens: null, input_price: 2, output_price: 2 }),
      ]
      expect(validateIntervals(intervals, 'token')).toBeNull()
    })

    it('rejects overlapping intervals', () => {
      const intervals: IntervalFormEntry[] = [
        makeInterval({ min_tokens: 0, max_tokens: 250000, input_price: 1, output_price: 1 }),
        makeInterval({ min_tokens: 200000, max_tokens: 500000, input_price: 2, output_price: 2 }),
      ]
      expect(validateIntervals(intervals, 'token')).toEqual({
        key: 'admin.channels.intervalValidation.overlap',
        params: { previousIndex: 1, currentIndex: 2, previousMax: 250000, currentMin: 200000 },
      })
    })

    it('defaults mode to token when omitted', () => {
      const intervals: IntervalFormEntry[] = [
        makeInterval({ min_tokens: 0, max_tokens: null, input_price: 1, output_price: 1 }),
        makeInterval({ min_tokens: 100, max_tokens: 200, input_price: 2, output_price: 2 }),
      ]
      expect(validateIntervals(intervals)).toEqual({ key: 'admin.channels.intervalValidation.unboundedLast', params: { index: 1 } })
    })
  })

  describe('image / per_request mode', () => {
    it('allows multiple unbounded tiers identified by label', () => {
      const intervals: IntervalFormEntry[] = [
        makeInterval({ tier_label: '1K', per_request_price: 0.04 }),
        makeInterval({ tier_label: '2K', per_request_price: 0.06 }),
        makeInterval({ tier_label: '4K', per_request_price: 0.08 }),
      ]
      expect(validateIntervals(intervals, 'image')).toBeNull()
      expect(validateIntervals(intervals, 'per_request')).toBeNull()
    })

    it('still rejects negative prices', () => {
      const intervals: IntervalFormEntry[] = [
        makeInterval({ tier_label: '1K', per_request_price: -1 }),
      ]
      expect(validateIntervals(intervals, 'image')).toEqual({
        key: 'admin.channels.intervalValidation.invalidPrice', params: { index: 1 }, field: 'per_request_price',
      })
    })

    it('still rejects max <= min on a single tier', () => {
      const intervals: IntervalFormEntry[] = [
        makeInterval({ tier_label: '1K', min_tokens: 100, max_tokens: 50, per_request_price: 0.04 }),
      ]
      expect(validateIntervals(intervals, 'image')).toEqual({
        key: 'admin.channels.intervalValidation.maxGreaterThanMin', params: { index: 1, max: 50, min: 100 },
      })
    })
  })
})

describe('localized interval issues', () => {
  it.each([
    [{ min_tokens: -1 }, 'negativeMin', { index: 1, value: -1 }],
    [{ min_tokens: NaN }, 'invalidMin', { index: 1 }],
    [{ min_tokens: 1.5 }, 'invalidMin', { index: 1 }],
    [{ max_tokens: Infinity }, 'invalidMax', { index: 1 }],
    [{ max_tokens: 1.5 }, 'invalidMax', { index: 1 }],
    [{ max_tokens: 0 }, 'maxPositive', { index: 1, value: 0 }],
    [{ max_tokens: -1 }, 'maxPositive', { index: 1, value: -1 }],
    [{ min_tokens: 5, max_tokens: 5 }, 'maxGreaterThanMin', { index: 1, min: 5, max: 5 }],
  ] as const)('reports bounds for %o', (entry, kind, params) => {
    expect(validateIntervals([makeInterval(entry)])).toEqual({ key: `admin.channels.intervalValidation.${kind}`, params })
  })

  it('reports gaps by sorted interval position without mutating the input', () => {
    const intervals = [makeInterval({ min_tokens: 150 }), makeInterval({ max_tokens: 100 })]
    expect(validateIntervals(intervals)).toEqual({
      key: 'admin.channels.intervalValidation.gap',
      params: { previousIndex: 1, currentIndex: 2, previousMax: 100, currentMin: 150 },
    })
    expect(intervals[0].min_tokens).toBe(150)
    expect(validateIntervals(intervals, 'image')).toBeNull()
  })

  it.each([0, -1, 'bad', 1e-7, 1_000_000])('reports the multiplier field for %s', (value) => {
    expect(validateIntervals([makeInterval({ cache_write_multiplier: value })])).toEqual({
      key: 'admin.channels.intervalValidation.invalidMultiplier',
      params: { index: 1 },
      field: 'cache_write_multiplier',
    })
  })

  it.each(['input_price', 'output_price', 'cache_write_price', 'cache_write_1h_price', 'cache_read_price', 'per_request_price'] as const)(
    'reports the exact invalid price field %s', (field) => {
      expect(validateIntervals([makeInterval({ [field]: 'NaN' })])).toEqual({
        key: 'admin.channels.intervalValidation.invalidPrice', params: { index: 1 }, field,
      })
    },
  )

  it('allows empty lists, zero prices, empty prices and valid multipliers', () => {
    expect(validateIntervals([])).toBeNull()
    expect(validateIntervals([makeInterval({ input_price: 0, output_price: '', output_multiplier: 1e-6, input_multiplier: 999999.999999 })])).toBeNull()
  })
})
