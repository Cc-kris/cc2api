import type { CurrencyAmounts, DashboardStats } from '@/types/payment'
import { formatPaymentAmount, normalizePaymentCurrency } from '@/components/payment/currency'

function normalizeCurrencyCode(raw: string): string {
  return String(raw || '').trim().toUpperCase()
}

export function getCurrencyAmount(amounts: CurrencyAmounts | null | undefined, currency: string): number {
  if (!amounts || typeof amounts !== 'object') return 0
  const target = normalizeCurrencyCode(currency)
  for (const [key, value] of Object.entries(amounts)) {
    if (normalizeCurrencyCode(key) === target) {
      const numeric = Number(value)
      return Number.isFinite(numeric) ? numeric : 0
    }
  }
  return 0
}

export function listDashboardCurrencies(stats: DashboardStats | null | undefined): string[] {
  if (!stats) return []
  const codes = new Set<string>()
  const addMapKeys = (map: Record<string, unknown> | null | undefined) => {
    if (!map || typeof map !== 'object') return
    for (const key of Object.keys(map)) {
      const normalized = normalizePaymentCurrency(key)
      if (normalized) codes.add(normalized)
    }
  }

  addMapKeys(stats.total_amount)
  addMapKeys(stats.today_amount)
  addMapKeys(stats.avg_amount)
  for (const day of stats.daily_series || []) addMapKeys(day?.amount)
  for (const method of stats.payment_methods || []) addMapKeys(method?.amount)
  addMapKeys(stats.top_users)

  return [...codes].sort((a, b) => a.localeCompare(b))
}

export interface FormattedCurrencyEntry {
  currency: string
  amount: number
  formatted: string
}

export function formatCurrencyBreakdown(
  amounts: CurrencyAmounts | null | undefined,
  locale?: string,
): FormattedCurrencyEntry[] {
  if (!amounts || typeof amounts !== 'object') return []
  const entries = new Map<string, number>()
  for (const [key, rawValue] of Object.entries(amounts)) {
    const currency = normalizePaymentCurrency(key)
    const numeric = Number(rawValue)
    const value = Number.isFinite(numeric) ? numeric : 0
    entries.set(currency, (entries.get(currency) ?? 0) + value)
  }
  return [...entries.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([currency, amount]) => ({
      currency,
      amount,
      formatted: formatPaymentAmount(amount, currency, locale),
    }))
}
