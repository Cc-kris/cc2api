import { describe, expect, it } from 'vitest'

import en from '../locales/en'
import zh from '../locales/zh'

const REQUIRED_HEADER_OVERRIDE_KEYS = [
  'title',
  'hint',
  'info',
  'namePlaceholder',
  'valuePlaceholder',
  'addRow',
  'importJson',
  'importJsonApply',
  'importJsonCancel',
  'importJsonHint',
  'importJsonInvalid',
  'copyJson',
  'emptyValueHint',
  'invalidName',
  'blockedName',
  'duplicateName',
  'invalidValue',
  'tooManyEntries'
] as const

const REQUIRED_GROK_BASE_URL_KEYS = ['title', 'hint', 'placeholder', 'required', 'invalid'] as const

describe('Grok account locale keys', () => {
  it.each([
    ['zh', zh],
    ['en', en]
  ])('contains every account setting label in %s', (_name, locale) => {
    const { grokClientToolCache, headerOverride, grokCustomBaseUrl } = locale.admin.accounts

    expect(grokClientToolCache.title).toEqual(expect.any(String))
    expect(grokClientToolCache.hint).toEqual(expect.any(String))

    for (const key of REQUIRED_HEADER_OVERRIDE_KEYS) {
      expect(headerOverride[key]).toEqual(expect.any(String))
      expect(headerOverride[key].length).toBeGreaterThan(0)
    }

    for (const key of REQUIRED_GROK_BASE_URL_KEYS) {
      expect(grokCustomBaseUrl[key]).toEqual(expect.any(String))
      expect(grokCustomBaseUrl[key].length).toBeGreaterThan(0)
    }

    expect(grokCustomBaseUrl.presets.cli).toEqual(expect.any(String))
    expect(grokCustomBaseUrl.presets.official).toEqual(expect.any(String))
  })

  it.each([['zh', zh], ['en', en]])('translates the shared Grok authorization form in %s', (_name, locale) => {
    const oauth = locale.admin.accounts.oauth.grok
    for (const key of [
      'title', 'accountLabel', 'followSteps', 'step1GenerateUrl', 'generateAuthUrl', 'step2OpenUrl',
      'openUrlDesc', 'importantNotice', 'step3EnterCode', 'authCodeDesc', 'authCode',
      'authCodePlaceholder', 'authCodeHint', 'refreshTokenAuth', 'refreshTokenDesc',
      'refreshTokenPlaceholder', 'validating', 'validateAndCreate', 'pleaseEnterRefreshToken',
      'failedToGenerateUrl', 'missingExchangeParams', 'failedToExchangeCode', 'failedToValidateRT',
      'ssoCookieAuth', 'ssoCookieDesc', 'ssoCookieLabel', 'ssoCookiePlaceholder', 'ssoCookieHint',
      'convertingSSO', 'convertSSOAndCreate', 'failedToConvertSSO'
    ] as const) {
      expect(oauth[key].trim()).not.toBe('')
    }
    expect(oauth.authCodePlaceholder).toContain('state')
    expect(oauth.errors.GROK_OAUTH_INVALID_STATE.trim()).not.toBe('')
    expect(Object.keys(en.admin.accounts.oauth.grok).sort()).toEqual(Object.keys(zh.admin.accounts.oauth.grok).sort())
  })
})
