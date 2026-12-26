import { describe, expect, it } from 'vitest'
import {
  formatCurrencyBreakdown,
  getCurrencyAmount,
  listDashboardCurrencies,
} from '../dashboardCurrency'
import type { DashboardStats } from '@/types/payment'

describe('dashboardCurrency helpers', () => {
  it('handles empty and undefined top_users cleanly', () => {
    const stats: DashboardStats = {
      today_amount: {},
      total_amount: {},
      today_count: 0,
      total_count: 0,
      avg_amount: {},
      daily_series: [],
      payment_methods: [],
      top_users: {},
    }
    expect(listDashboardCurrencies(stats)).toEqual([])
    expect(listDashboardCurrencies({ ...stats, top_users: { USD: [] } })).toEqual([])
    expect(listDashboardCurrencies(null)).toEqual([])
    expect(listDashboardCurrencies(undefined)).toEqual([])
  })

  it('guards against array and malformed top_users and amount maps', () => {
    const malformed = {
      today_amount: [10, 20],
      total_amount: { '': 10, '123': 20, invalid: 30 },
      today_count: 1,
      total_count: 1,
      avg_amount: null,
      daily_series: [{ date: '2026-12-01', amount: [], count: 1 }],
      payment_methods: [{ type: 'stripe', amount: { INVALID: 5 }, count: 1 }],
      top_users: [{ user_id: 1, email: 'a@example.com', amount: 50 }],
    } as unknown as DashboardStats

    expect(listDashboardCurrencies(malformed)).toEqual([])
    expect(formatCurrencyBreakdown([] as unknown as Record<string, number>)).toEqual([])
    expect(getCurrencyAmount([] as unknown as Record<string, number>, 'USD')).toBe(0)
  })

  it('extracts sorted valid USD and CNY currencies including non-empty top_users entries', () => {
    const stats: DashboardStats = {
      today_amount: { usd: 25 },
      total_amount: { CNY: 100, invalid: 99 },
      today_count: 2,
      total_count: 3,
      avg_amount: {},
      daily_series: [],
      payment_methods: [],
      top_users: {
        EUR: [],
        USD: [{ user_id: 1, email: 'usd@example.com', amount: 25 }],
        CNY: [{ user_id: 2, email: 'cny@example.com', amount: 100 }],
      },
    }

    expect(listDashboardCurrencies(stats)).toEqual(['CNY', 'USD'])
    expect(formatCurrencyBreakdown({ USD: 50, CNY: 100, bad_code: 10 }, 'en-US').map(e => e.currency)).toEqual([
      'CNY',
      'USD',
    ])
  })
})
