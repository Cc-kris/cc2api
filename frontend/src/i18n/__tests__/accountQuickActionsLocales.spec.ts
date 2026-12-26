import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '../locales/en'
import zh from '../locales/zh'
import de from '../locales/de'
import fr from '../locales/fr'
import ru from '../locales/ru'

const keys = [
  'admin.accounts.priorityQuick.raise',
  'admin.accounts.priorityQuick.lower',
  'admin.accounts.priorityQuick.editHint',
  'admin.accounts.priorityQuick.failed',
  'admin.accounts.import.dropHint',
  'admin.accounts.openUpstreamSite'
]

describe('V09-T21 account quick action messages', () => {
  it.each(['en', 'zh', 'de', 'fr', 'ru'])('renders messages in %s with the existing English admin fallback', locale => {
    const { t, te } = createI18n({ legacy: false, locale, fallbackLocale: 'en', fallbackWarn: false, missingWarn: false, messages: { en, zh, de, fr, ru } }).global
    for (const key of keys) {
      expect(te(key, locale === 'zh' ? 'zh' : 'en')).toBe(true)
      expect(t(key)).not.toBe(key)
      expect(t(key).trim()).not.toBe('')
    }
  })
})
