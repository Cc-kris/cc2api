import { describe, expect, it } from 'vitest'

import en from '../locales/en'
import zh from '../locales/zh'

const REQUIRED_KEYS = [
  'tierMissing',
  'actionForcePriority',
  'userScope',
  'userScopeAll',
  'userScopeHint',
  'userSelectorPlaceholder',
  'userSelectorSearching',
  'userSelectorNoResults',
  'userSelectorLoadFailed',
  'userSelectorUnknownUser',
  'userSelectorDeletedUser',
  'userSelectorDisabledUser',
  'userSelectorRemove',
  'summaryTarget',
  'summaryAllModels',
  'summaryNoFallback',
  'summaryUsers',
  'summaryAllUsers'
] as const

describe('OpenAI Fast/Flex policy locale keys', () => {
  it.each([
    ['zh', zh],
    ['en', en]
  ])('contains every user-scope and summary label in %s', (_name, locale) => {
    const policy = locale.admin.settings.openaiFastPolicy
    for (const key of REQUIRED_KEYS) {
      expect(policy[key], key).toEqual(expect.any(String))
      expect(policy[key].trim(), key).not.toBe('')
    }
  })

  it('keeps interpolation placeholders in both languages', () => {
    for (const locale of [en, zh]) {
      const policy = locale.admin.settings.openaiFastPolicy
      expect(policy.userSelectorUnknownUser).toContain('{id}')
      expect(policy.summaryTarget).toContain('{action}')
      expect(policy.summaryTarget).toContain('{fallback}')
      expect(policy.summaryAllModels).toContain('{action}')
    }
  })
})
