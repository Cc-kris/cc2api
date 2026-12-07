import { describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import { extractI18nErrorMessage, hasI18nKey } from '@/utils/apiError'

describe('hasI18nKey (V08-T52 unified te fallback)', () => {
  it('accepts a key present only in the English fallback locale', () => {
    const te = vi.fn((key: string, locale?: string) => locale === 'en' && key === 'only.en')
    expect(hasI18nKey(te, 'only.en')).toBe(true)
  })

  it('rejects a key missing from both the active locale and English', () => {
    const te = vi.fn(() => false)
    expect(hasI18nKey(te, 'missing.key')).toBe(false)
  })

  it('tolerates a missing te function', () => {
    expect(hasI18nKey(undefined, 'any.key')).toBe(false)
  })
})

describe('extractI18nErrorMessage with a non-English active locale', () => {
  it('renders a key that only exists in English instead of falling back to the raw message', () => {
    const i18n = createI18n({
      legacy: false,
      locale: 'de',
      fallbackLocale: 'en',
      messages: { de: { payment: {} }, en: { payment: { errors: { LOCKED: 'Payment is locked' } } } }
    })
    const te = (key: string, locale?: string) =>
      i18n.global.te(key, locale ?? 'de')
    const t: ((key: string, params?: Record<string, unknown>) => string) & {
      te?: typeof te
    } = (key) => {
      const resolved = i18n.global.t(key)
      return resolved === key && !hasI18nKey(te, key) ? key : resolved
    }
    t.te = te

    const message = extractI18nErrorMessage(
      { reason: 'LOCKED', message: 'raw backend text' },
      t,
      'payment.errors',
      'fallback',
    )
    expect(message).toBe('Payment is locked')
  })
})
