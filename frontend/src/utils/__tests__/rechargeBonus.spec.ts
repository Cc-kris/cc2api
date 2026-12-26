import { describe, expect, it } from 'vitest'
import {
  calculateCreditedBalance,
  calculateDiscountedPayBase,
  calculatePaymentFeeAmount,
  calculatePaymentTotalAmount,
  calculateRechargeBonus,
  calculateSubscriptionCNYBase,
  formatBonusPercent,
  formatRechargeMultiplier,
  hasAtMostDecimals,
  matchRechargeBonusTier,
  quoteRechargeBonus,
} from '../rechargeBonus'

describe('rechargeBonus utilities', () => {
  describe('matchRechargeBonusTier', () => {
    it('selects the largest tier not exceeding the payment amount', () => {
      const tiers = [
        { min_amount: 500, bonus_percent: 20 },
        { min_amount: 100, bonus_percent: 10 },
        { min_amount: 50, bonus_percent: 5 },
      ]
      expect(matchRechargeBonusTier(tiers, 49.99)).toBeNull()
      expect(matchRechargeBonusTier(tiers, 50)).toEqual({ min_amount: 50, bonus_percent: 5 })
      expect(matchRechargeBonusTier(tiers, 150)).toEqual({ min_amount: 100, bonus_percent: 10 })
      expect(matchRechargeBonusTier(tiers, 500)).toEqual({ min_amount: 500, bonus_percent: 20 })
      expect(matchRechargeBonusTier(tiers, 1000)).toEqual({ min_amount: 500, bonus_percent: 20 })
    })

    it('drops invalid and duplicate tiers safely', () => {
      const tiers = [
        { min_amount: -10, bonus_percent: 5 },
        { min_amount: 100, bonus_percent: 10 },
        { min_amount: 100, bonus_percent: 30 },
        { min_amount: 100.123, bonus_percent: 15 },
      ]
      expect(matchRechargeBonusTier(tiers, 100)).toEqual({ min_amount: 100, bonus_percent: 10 })
    })
  })

  describe('quoteRechargeBonus - bonus mode', () => {
    it('keeps payBase unchanged and credits base + bonus rounded to 2 decimals', () => {
      const quote = quoteRechargeBonus({
        paymentAmount: 150,
        multiplier: 1,
        tiers: [{ min_amount: 100, bonus_percent: 10 }],
        mode: 'bonus',
        currency: 'CNY',
      })
      expect(quote).toEqual({
        payBase: 150,
        credited: 165,
        bonus: 15,
        percent: 10,
        mode: 'bonus',
      })
    })

    it('applies 6-decimal multiplier before calculating bonus', () => {
      const quote = quoteRechargeBonus({
        paymentAmount: 100,
        multiplier: 0.142857,
        tiers: [{ min_amount: 100, bonus_percent: 10 }],
        mode: 'bonus',
        currency: 'CNY',
      })
      expect(calculateCreditedBalance(100, 0.142857)).toBe(14.29)
      expect(calculateRechargeBonus(14.29, 10)).toBe(1.43)
      expect(quote.credited).toBe(15.72)
      expect(quote.bonus).toBe(1.43)
      expect(quote.payBase).toBe(100)
    })

    it('returns no bonus when no tier matches', () => {
      const quote = quoteRechargeBonus({
        paymentAmount: 100,
        multiplier: 1.2,
        tiers: [{ min_amount: 200, bonus_percent: 10 }],
        mode: 'bonus',
      })
      expect(quote).toEqual({
        payBase: 100,
        credited: 120,
        bonus: 0,
        percent: 0,
        mode: 'bonus',
      })
    })
  })

  describe('quoteRechargeBonus - discount mode', () => {
    it('discounts payBase per currency precision and puts unpaid credit in bonus', () => {
      const cny = quoteRechargeBonus({
        paymentAmount: 100,
        multiplier: 0.14,
        tiers: [{ min_amount: 100, bonus_percent: 20 }],
        mode: 'discount',
        currency: 'CNY',
      })
      expect(cny).toEqual({
        payBase: 80,
        credited: 14,
        bonus: 2.8,
        percent: 20,
        mode: 'discount',
      })

      const jpy = quoteRechargeBonus({
        paymentAmount: 1005,
        multiplier: 0.01,
        tiers: [{ min_amount: 1000, bonus_percent: 15 }],
        mode: 'discount',
        currency: 'JPY',
      })
      expect(calculateDiscountedPayBase(1005, 15, 'JPY')).toBe(854)
      expect(jpy.payBase).toBe(854)
      expect(jpy.credited).toBe(10.05)
      expect(jpy.bonus).toBe(1.51)
    })

    it('fails safe to no discount when historical tier percent >= 100', () => {
      const quote = quoteRechargeBonus({
        paymentAmount: 100,
        multiplier: 1,
        tiers: [{ min_amount: 100, bonus_percent: 100 }],
        mode: 'discount',
        currency: 'CNY',
      })
      expect(quote).toEqual({
        payBase: 100,
        credited: 100,
        bonus: 0,
        percent: 0,
        mode: 'discount',
      })
    })
  })

  describe('fee, fx conversion, and multiplier formatting', () => {
    it('rounds fees up to currency minor unit matching backend CalculatePayAmountForCurrency', () => {
      expect(calculatePaymentFeeAmount(10, 1.5, 'CNY')).toBe(0.15)
      expect(calculatePaymentFeeAmount(10, 1.51, 'CNY')).toBe(0.16)
      expect(calculatePaymentTotalAmount(10, 1.51, 'CNY')).toBe(10.16)
      expect(calculatePaymentFeeAmount(100, 1.5, 'JPY')).toBe(2)
      expect(calculatePaymentTotalAmount(100, 1.5, 'JPY')).toBe(102)
    })

    it('converts USD subscription price to CNY using 1 CNY = rate_to_usd USD', () => {
      expect(calculateSubscriptionCNYBase(10, '0.14', 'CNY')).toBe(71.43)
      expect(calculateSubscriptionCNYBase(10, 0.14, 'CNY')).toBe(71.43)
      expect(calculateSubscriptionCNYBase(10, 0, 'CNY')).toBeNull()
      expect(calculateSubscriptionCNYBase(10, null, 'CNY')).toBeNull()
    })

    it('validates and formats 2–6 decimal recharge multipliers', () => {
      expect(hasAtMostDecimals('0.142857', 6)).toBe(true)
      expect(hasAtMostDecimals('0.1428571', 6)).toBe(false)
      expect(formatRechargeMultiplier(1)).toBe('1.00')
      expect(formatRechargeMultiplier(0.5)).toBe('0.50')
      expect(formatRechargeMultiplier(0.142857)).toBe('0.142857')
      expect(formatRechargeMultiplier(0.142)).toBe('0.142')
      expect(formatBonusPercent(10)).toBe('10')
      expect(formatBonusPercent(12.5)).toBe('12.5')
    })
  })
})
