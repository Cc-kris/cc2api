import { describe, expect, it } from 'vitest'
import { getAccountAuthAttempts } from '../accountAuthAttempts'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

describe('Ops credential attempt details', () => {
  it('keeps only recognized metadata and ignores inference attempts and arbitrary text', () => {
    const raw = JSON.stringify([
      { stage: 'inference', upstream_status_code: 429 },
      { stage: 'account_auth', scope: 'account', reason: 'grok_oauth_credentials_missing', message: 'fixture-secret' },
      { stage: 'account_auth', scope: 'fixture-secret', reason: 'constructor', detail: 'fixture-secret' },
    ])
    const attempts = getAccountAuthAttempts(raw)
    expect(attempts).toEqual([{ scope: 'account', reason: 'missing' }, {}])
    expect(JSON.stringify(attempts)).not.toContain('fixture-secret')
    expect(getAccountAuthAttempts('{broken')).toEqual([])
  })

  it('has labels in both languages for the badge, filter and known reasons', () => {
    const english = en.admin.ops
    const chinese = zh.admin.ops
    expect(english.errorLog.typeAccountAuth).not.toEqual(chinese.errorLog.typeAccountAuth)
    expect(english.errorDetails.phase.accountAuth).not.toEqual(chinese.errorDetails.phase.accountAuth)
    expect(english.errorReasons.accountAuthError).not.toEqual(chinese.errorReasons.accountAuthError)
    const englishReasons = english.errorDetail.accountAuthAttempt.reasons
    const chineseReasons = chinese.errorDetail.accountAuthAttempt.reasons
    expect(Object.keys(chineseReasons)).toEqual(Object.keys(englishReasons))
    expect(Object.values(chineseReasons)).toHaveLength(10)
    expect(Object.values(chineseReasons).every(Boolean)).toBe(true)
  })

  it('defines the detail labels and result filter text in English and Chinese', () => {
    expect(en.admin.ops.errorDetail.apiKey).toBe('API Key')
    expect(zh.admin.ops.errorDetail.apiKey).toBe('API Key')
    expect(en.admin.ops.unifiedErrorDetail.fields.occurrenceTime).toBe('Occurrence Time')
    expect(zh.admin.ops.unifiedErrorDetail.fields.occurrenceTime).toBe('发生时间')
    expect(en.admin.ops.unifiedErrors.filter).toBe('Query')
    expect(zh.admin.ops.unifiedErrors.filter).toBe('查询')
  })
})
