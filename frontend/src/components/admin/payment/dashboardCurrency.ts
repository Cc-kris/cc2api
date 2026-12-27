import type { CurrencyAmounts, DashboardStats } from '@/types/payment'
import { formatPaymentAmount } from '@/components/payment/currency'

function normalizeCurrencyCode(raw: string): string {
  return String(raw || '').trim().toUpperCase()
}

function validCurrencyCode(raw: string): string | null {
  const normalized = normalizeCurrencyCode(raw)
  return /^[A-Z]{3}$/.test(normalized) ? normalized : null
}

export function getCurrencyAmount(amounts: CurrencyAmounts | null | undefined, currency: string): number {
  if (!amounts || typeof amounts !== 'object' || Array.isArray(amounts)) return 0
  const target = normalizeCurrencyCode(currency)
  if (!target) return 0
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
  const addMapKeys = (map: unknown) => {
    if (!map || typeof map !== 'object' || Array.isArray(map)) return
    for (const key of Object.keys(map as Record<string, unknown>)) {
      const valid = validCurrencyCode(key)
      if (valid) codes.add(valid)
    }
  }

  addMapKeys(stats.total_amount)
  addMapKeys(stats.today_amount)
  addMapKeys(stats.avg_amount)
  if (Array.isArray(stats.daily_series)) {
    for (const day of stats.daily_series) addMapKeys(day?.amount)
  }
  if (Array.isArray(stats.payment_methods)) {
    for (const method of stats.payment_methods) addMapKeys(method?.amount)
  }
  if (stats.top_users && typeof stats.top_users === 'object' && !Array.isArray(stats.top_users)) {
    for (const [key, list] of Object.entries(stats.top_users)) {
      const valid = validCurrencyCode(key)
      if (valid && Array.isArray(list) && list.length > 0) {
        codes.add(valid)
      }
    }
  }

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
  if (!amounts || typeof amounts !== 'object' || Array.isArray(amounts)) return []
  const entries = new Map<string, number>()
  for (const [key, rawValue] of Object.entries(amounts)) {
    const currency = validCurrencyCode(key)
    if (!currency) continue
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
