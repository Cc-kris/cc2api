import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import en from '../locales/en'
import zh from '../locales/zh'

const HINT_KEY = 'admin.settings.gatewayForwarding.claudeOAuthSystemPromptBlocksHint'
const EXPECTED_TOKENS = [
  '{billing_header}',
  '{cc_version}',
  '{fp}',
  '{claude_code_system_prompt}',
  '{claude_code_expansion_prompt}'
]

describe('claudeOAuthSystemPromptBlocksHint placeholder escaping', () => {
  it.each([
    ['en', en],
    ['zh', zh]
  ])('renders literal brace tokens in %s without empty interpolation gaps', (localeName, messages) => {
    const i18n = createI18n({
      legacy: false,
      locale: localeName,
      fallbackLocale: localeName,
      messages: { [localeName]: messages as unknown as Record<string, unknown> }
    })

    const rendered = i18n.global.t(HINT_KEY)

    for (const token of EXPECTED_TOKENS) {
      expect(rendered).toContain(token)
    }
    expect(rendered).not.toContain(', ,')
    expect(rendered).not.toContain('、、')
  })
})
