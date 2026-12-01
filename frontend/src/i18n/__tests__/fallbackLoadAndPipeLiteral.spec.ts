import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import en from '../locales/en'
import zh from '../locales/zh'
import { i18n, loadLocaleMessages } from '../index'

const INVALID_NAME_KEY = 'admin.accounts.headerOverride.invalidName'

describe('locale fallback loading', () => {
  it('registers English messages when a non-English locale is loaded first', async () => {
    expect(i18n.global.getLocaleMessage('en')).toEqual({})

    await loadLocaleMessages('de')

    const english = i18n.global.getLocaleMessage('en') as Record<string, unknown>
    expect(Object.keys(english).length).toBeGreaterThan(0)
    expect(i18n.global.t('admin.accounts.oauth.manualAuth', 'en')).not.toBe('admin.accounts.oauth.manualAuth')
  })
})

describe('header name validation copy', () => {
  it.each([
    ['en', en],
    ['zh', zh]
  ])('renders the full %s invalidName message including the trailing characters', (_name, locale) => {
    const instance = createI18n({
      legacy: false,
      locale: 'en',
      fallbackLocale: 'en',
      messages: { en: locale as unknown as Record<string, string> }
    })
    const rendered = instance.global.t(INVALID_NAME_KEY)

    expect(rendered).toContain('`|~')
    expect(rendered.endsWith('~ are allowed)') || rendered.endsWith('~ 字符）')).toBe(true)
  })
})
