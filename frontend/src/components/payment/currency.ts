export const DEFAULT_PAYMENT_CURRENCY = 'CNY'

const KNOWN_CURRENCY_SYMBOLS: Record<string, string> = {
  USD: '$',
  CNY: '¥',
  JPY: '¥',
  EUR: '€',
  GBP: '£',
  HKD: 'HK$',
  SGD: 'S$',
  TWD: 'NT$',
  KRW: '₩',
  AUD: 'A$',
  CAD: 'C$',
}

export function currencySymbol(currency?: string | null): string {
  const code = String(currency || '').trim().toUpperCase()
  const resolved = /^[A-Z]{3}$/.test(code) ? code : 'USD'
  if (KNOWN_CURRENCY_SYMBOLS[resolved]) {
    return KNOWN_CURRENCY_SYMBOLS[resolved]
  }
  try {
    const parts = new Intl.NumberFormat('en-US', {
      style: 'currency',
      currency: resolved,
      currencyDisplay: 'narrowSymbol',
    }).formatToParts(0)
    const symbolPart = parts.find((p) => p.type === 'currency')
    return symbolPart?.value || `${resolved} `
  } catch {
    return '$'
  }
}

export function normalizePaymentCurrency(currency?: string | null): string {
  const normalized = String(currency || '').trim().toUpperCase()
  return /^[A-Z]{3}$/.test(normalized) ? normalized : DEFAULT_PAYMENT_CURRENCY
}

function paymentCurrencyFractionDigits(currency: string): number {
  try {
    return new Intl.NumberFormat(undefined, {
      style: 'currency',
      currency,
    }).resolvedOptions().maximumFractionDigits ?? 2
  } catch {
    return 2
  }
}

export function formatPaymentAmount(amount: number, currency?: string | null, locale?: string): string {
  const normalized = normalizePaymentCurrency(currency)
  const fractionDigits = paymentCurrencyFractionDigits(normalized)
  try {
    return new Intl.NumberFormat(locale || undefined, {
      style: 'currency',
      currency: normalized,
      currencyDisplay: 'narrowSymbol',
      minimumFractionDigits: fractionDigits,
      maximumFractionDigits: fractionDigits,
    }).format(Number.isFinite(amount) ? amount : 0)
  } catch {
    return `${normalized} ${(Number.isFinite(amount) ? amount : 0).toFixed(fractionDigits)}`
  }
}
