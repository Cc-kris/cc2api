import { describe, expect, it } from 'vitest'
import de from '../locales/de'
import en from '../locales/en'
import fr from '../locales/fr'
import ru from '../locales/ru'
import zh from '../locales/zh'

const LOCALES = { en, zh, de, fr, ru } as const

const REQUIRED_KEYS = [
  'usage.live',
  'admin.groups.audioPricing.title',
  'admin.groups.audioPricing.description',
  'admin.groups.audioPricing.realtimeLabel',
  'admin.groups.audioPricing.ttsLabel',
  'admin.groups.audioPricing.sttLabel',
  'admin.groups.audioPricing.hint',
  'admin.groups.audioPricing.invalid',
  'admin.groups.openaiLive.title',
  'admin.groups.openaiLive.allow',
  'admin.groups.openaiLive.enabled',
  'admin.groups.openaiLive.disabled',
  'admin.groups.openaiLive.hint',
  'admin.groups.openaiLive.warningTitle',
  'admin.groups.openaiLive.unsupportedMessage',
  'admin.groups.openaiLive.unsupportedReason',
  'admin.groups.openaiLive.checkFailedMessage',
  'admin.groups.openaiLive.checkFailedReason',
  'admin.groups.openaiLive.confirmEnable',
  'admin.accounts.vertexGeminiLabel',
  'admin.accounts.gemini.explicitCache.upstreamLabel',
  'admin.accounts.gemini.explicitCache.upstreamHint',
  'admin.accounts.gemini.explicitCache.maxTtlLabel',
  'admin.accounts.gemini.explicitCache.maxTtlPlaceholder',
  'admin.accounts.gemini.explicitCache.maxTtlHint',
  'admin.accounts.gemini.explicitCache.maxTtlInvalid',
  'admin.accounts.gemini.quotaPolicy.thirdPartyApiKey',
] as const

function getByPath(obj: Record<string, unknown>, path: string): unknown {
  let current: unknown = obj
  for (const seg of path.split('.')) {
    if (typeof current !== 'object' || current === null || !(seg in current)) {
      return undefined
    }
    current = (current as Record<string, unknown>)[seg]
  }
  return current
}

function extractPlaceholders(value: string): string[] {
  return [...new Set([...value.matchAll(/\{[\w.-]+\}/g)].map((m) => m[0]))].sort()
}

describe('V11 P4-B 5-locale direct key parity (no English fallback)', () => {
  it('defines all required keys with matching placeholders across en, zh, de, fr, ru', () => {
    for (const key of REQUIRED_KEYS) {
      const enVal = getByPath(en as unknown as Record<string, unknown>, key)
      expect(typeof enVal, `en missing ${key}`).toBe('string')
      const expectedPlaceholders = extractPlaceholders(enVal as string)

      for (const [locale, messages] of Object.entries(LOCALES)) {
        const val = getByPath(messages as unknown as Record<string, unknown>, key)
        expect(typeof val, `${locale} missing ${key}`).toBe('string')
        expect((val as string).trim().length, `${locale} empty ${key}`).toBeGreaterThan(0)
        expect(
          extractPlaceholders(val as string),
          `${locale} placeholder mismatch for ${key}`
        ).toEqual(expectedPlaceholders)
      }
    }
  })
})
