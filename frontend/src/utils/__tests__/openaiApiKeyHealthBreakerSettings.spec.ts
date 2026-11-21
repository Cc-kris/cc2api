import { describe, expect, it } from 'vitest'
import {
  defaultOpenAIAPIKeyHealthBreakerSettings,
  invalidOpenAIAPIKeyHealthBreakerFields,
  normalizeOpenAIAPIKeyHealthBreakerSettings,
  openAIAPIKeyHealthBreakerSettingsValid,
} from '../openaiApiKeyHealthBreakerSettings'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'

describe('openai api key health breaker settings', () => {
  it('defaults to disabled with 2/10/5 when the key is absent', () => {
    expect(normalizeOpenAIAPIKeyHealthBreakerSettings(undefined)).toEqual({ enabled: false, window_minutes: 2, failure_threshold: 10, cooldown_minutes: 5 })
    expect(normalizeOpenAIAPIKeyHealthBreakerSettings(null)).toEqual(defaultOpenAIAPIKeyHealthBreakerSettings())
    expect(normalizeOpenAIAPIKeyHealthBreakerSettings([])).toEqual(defaultOpenAIAPIKeyHealthBreakerSettings())
  })

  it('falls back per field for missing or out-of-range values', () => {
    expect(normalizeOpenAIAPIKeyHealthBreakerSettings({ enabled: true, window_minutes: 61, failure_threshold: '5', cooldown_minutes: 1.5 })).toEqual({
      enabled: true, window_minutes: 2, failure_threshold: 10, cooldown_minutes: 5,
    })
  })

  it('keeps valid server values on reload representation', () => {
    expect(normalizeOpenAIAPIKeyHealthBreakerSettings({ enabled: true, window_minutes: 60, failure_threshold: 10000, cooldown_minutes: 1 })).toEqual({
      enabled: true, window_minutes: 60, failure_threshold: 10000, cooldown_minutes: 1,
    })
  })

  it('validates integer ranges at both ends', () => {
    const base = defaultOpenAIAPIKeyHealthBreakerSettings()
    expect(openAIAPIKeyHealthBreakerSettingsValid(base)).toBe(true)
    expect(openAIAPIKeyHealthBreakerSettingsValid({ ...base, window_minutes: 0 })).toBe(false)
    expect(openAIAPIKeyHealthBreakerSettingsValid({ ...base, window_minutes: 60 })).toBe(true)
    expect(openAIAPIKeyHealthBreakerSettingsValid({ ...base, failure_threshold: 10001 })).toBe(false)
    expect(openAIAPIKeyHealthBreakerSettingsValid({ ...base, failure_threshold: 10000 })).toBe(true)
    expect(openAIAPIKeyHealthBreakerSettingsValid({ ...base, cooldown_minutes: 61 })).toBe(false)
    expect(invalidOpenAIAPIKeyHealthBreakerFields({ ...base, window_minutes: 2.5, cooldown_minutes: 0 })).toEqual(['window_minutes', 'cooldown_minutes'])
  })

  it('provides EN and ZH descriptions for every field', () => {
    for (const locale of [en, zh]) {
      const s = locale.admin.settings.openaiApiKeyHealthBreaker
      for (const key of ['title', 'description', 'enabled', 'enabledHint', 'windowMinutes', 'windowMinutesHint', 'failureThreshold', 'failureThresholdHint', 'cooldownMinutes', 'cooldownMinutesHint', 'invalid', 'saved', 'saveFailed']) {
        expect(s[key as keyof typeof s]).toBeTruthy()
      }
    }
    expect(en.admin.settings.openaiApiKeyHealthBreaker.description).toContain('does not clear')
    expect(zh.admin.settings.openaiApiKeyHealthBreaker.description).toContain('不会清空')
  })
})
