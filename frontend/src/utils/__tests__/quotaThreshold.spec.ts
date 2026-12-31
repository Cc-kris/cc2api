import { describe, expect, it } from 'vitest'
import {
  parseQuotaDisabledExtra,
  parseQuotaThresholdExtra,
  percentToQuotaThreshold,
  quotaThresholdToPercent
} from '../quotaThreshold'

describe('quotaThreshold', () => {
  it('R25-01: converts all 1001 steps (0.0..100.0 step 0.1) to exact integer thousandths', () => {
    for (let i = 0; i <= 1000; i++) {
      const percentNum = i / 10
      const percentStr = percentNum.toFixed(1)
      const expected = i / 1000
      expect(percentToQuotaThreshold(percentNum)).toBe(expected)
      expect(percentToQuotaThreshold(percentStr)).toBe(expected)
    }

    expect(percentToQuotaThreshold(56.7)).toBe(0.567)
    expect(percentToQuotaThreshold(81.4)).toBe(0.814)
    expect(percentToQuotaThreshold(92.3)).toBe(0.923)
    expect(Object.is(percentToQuotaThreshold(-0), 0)).toBe(true)
  })

  it('handles empty, out-of-range, and non-finite inputs', () => {
    expect(percentToQuotaThreshold(null)).toBeNull()
    expect(percentToQuotaThreshold(undefined)).toBeNull()
    expect(percentToQuotaThreshold('')).toBeNull()
    expect(percentToQuotaThreshold('   ')).toBeNull()
    expect(Number.isNaN(percentToQuotaThreshold(-0.1))).toBe(true)
    expect(Number.isNaN(percentToQuotaThreshold(100.1))).toBe(true)
    expect(Number.isNaN(percentToQuotaThreshold('Infinity'))).toBe(true)
    expect(Number.isNaN(percentToQuotaThreshold('abc'))).toBe(true)
  })

  it('parses legacy threshold numbers/strings and boolean/number/string disable flags', () => {
    expect(parseQuotaThresholdExtra(0.9234)).toBe(0.9234)
    expect(parseQuotaThresholdExtra('0.85')).toBe(0.85)
    expect(parseQuotaThresholdExtra('  0.0004  ')).toBe(0.0004)
    expect(parseQuotaThresholdExtra('')).toBeNull()
    expect(parseQuotaThresholdExtra('NaN')).toBeNull()
    expect(parseQuotaThresholdExtra(Infinity)).toBeNull()

    expect(quotaThresholdToPercent(0.9234, { positiveOnly: true })).toBe(92.3)
    expect(quotaThresholdToPercent('0.85', { positiveOnly: true })).toBe(85)
    expect(quotaThresholdToPercent(0.0004, { positiveOnly: true })).toBe(0)
    expect(quotaThresholdToPercent(0, { positiveOnly: true })).toBeNull()
    expect(quotaThresholdToPercent(0)).toBe(0)
    expect(quotaThresholdToPercent(undefined)).toBeNull()

    expect(parseQuotaDisabledExtra(true)).toBe(true)
    expect(parseQuotaDisabledExtra(1)).toBe(true)
    expect(parseQuotaDisabledExtra('1')).toBe(true)
    expect(parseQuotaDisabledExtra('true')).toBe(true)
    expect(parseQuotaDisabledExtra(' TRUE ')).toBe(true)
    expect(parseQuotaDisabledExtra(false)).toBe(false)
    expect(parseQuotaDisabledExtra(0)).toBe(false)
    expect(parseQuotaDisabledExtra('0')).toBe(false)
    expect(parseQuotaDisabledExtra('false')).toBe(false)
    expect(parseQuotaDisabledExtra(undefined)).toBe(false)
  })
})
