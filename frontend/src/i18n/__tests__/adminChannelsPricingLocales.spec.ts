import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'

import en from '../locales/en'
import de from '../locales/de'
import fr from '../locales/fr'
import ru from '../locales/ru'
import zh from '../locales/zh'

const TIME_PRICING_KEYS = [
  'weekdaysOnly',
  'intervalHint',
  'inputMultiplier',
  'outputMultiplier',
  'cacheWriteMultiplier',
  'cacheReadMultiplier',
] as const

const LOCALES = { en, zh, de, fr, ru } as const
type LocaleName = keyof typeof LOCALES

function buildI18n(locale: LocaleName) {
  return createI18n({
    legacy: false,
    locale,
    fallbackLocale: 'en',
    messages: { en, [locale]: LOCALES[locale] },
  })
}

/**
 * Every value referenced by IntervalRow/PricingEntryCard must resolve in every
 * shipped locale. Before this spec existed, de/fr/ru rendered raw keys such as
 * `admin.channels.timePricing.inputMultiplier` in the channel editor.
 */
describe('admin.channels.timePricing resolves in every locale', () => {
  for (const locale of Object.keys(LOCALES) as LocaleName[]) {
    it(`${locale} renders localized period-multiplier labels`, () => {
      const { t } = buildI18n(locale).global
      for (const key of TIME_PRICING_KEYS) {
        const path = `admin.channels.timePricing.${key}`
        const value = t(path)
        expect(value, `${locale}: ${path} must not be the raw key`).not.toBe(path)
        expect(value.length, `${locale}: ${path} must be non-empty`).toBeGreaterThan(0)
      }
    })
  }

  it('de/fr/ru ship their own translations instead of leaning on the English fallback', () => {
    const english = en.admin.channels.timePricing
    for (const locale of ['de', 'fr', 'ru'] as const) {
      const { t } = buildI18n(locale).global
      for (const key of TIME_PRICING_KEYS) {
        expect(
          t(`admin.channels.timePricing.${key}`),
          `${locale} should translate timePricing.${key}`,
        ).not.toBe(english[key])
      }
    }
  })
})

describe('admin.channels reasoning-effort labels resolve in every locale', () => {
  const REASONING_KEYS = [
    'reasoningEffortMultipliers',
    'reasoningEffortMultipliersHint',
    'reasoningEffortLow',
    'reasoningEffortMedium',
    'reasoningEffortHigh',
    'reasoningEffortXhigh',
    'reasoningEffortMax',
    'reasoningEffortMultiplierInvalid',
    'reasoningEffortSourceGroup',
    'reasoningEffortSourceChannel',
  ] as const

  for (const locale of Object.keys(LOCALES) as LocaleName[]) {
    it(`${locale} renders localized reasoning-effort labels`, () => {
      const { t } = buildI18n(locale).global
      for (const key of REASONING_KEYS) {
        const path = `admin.channels.${key}`
        expect(t(path), `${locale}: ${path}`).not.toBe(path)
      }
    })
  }
})
