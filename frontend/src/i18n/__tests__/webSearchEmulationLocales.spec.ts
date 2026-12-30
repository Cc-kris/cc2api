import { describe, expect, it } from 'vitest'
import de from '../locales/de'
import en from '../locales/en'
import fr from '../locales/fr'
import ru from '../locales/ru'
import zh from '../locales/zh'

type Dict = Record<string, unknown>

function getAtPath(obj: Dict, path: string): unknown {
  return path.split('.').reduce<unknown>((cur, seg) => {
    if (!cur || typeof cur !== 'object') return undefined
    return (cur as Dict)[seg]
  }, obj)
}

function placeholders(text: string): string[] {
  return [...text.matchAll(/\{[^{}]+\}/g)].map(match => match[0]).sort()
}

function flatten(obj: Dict, prefix = ''): string[] {
  return Object.entries(obj).flatMap(([key, value]) => {
    const next = prefix ? `${prefix}.${key}` : key
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      return flatten(value as Dict, next)
    }
    return [next]
  })
}

const settingsKeys = flatten(en.admin.settings.webSearchEmulation as Dict, 'admin.settings.webSearchEmulation')
const accountKeys = [
  'admin.accounts.anthropic.webSearchEmulation',
  'admin.accounts.anthropic.webSearchEmulationDesc',
  'admin.accounts.anthropic.webSearchDefault',
  'admin.accounts.anthropic.webSearchEnabled',
  'admin.accounts.anthropic.webSearchDisabled'
]
const channelKeys = [
  'admin.channels.form.webSearchEmulation',
  'admin.channels.form.webSearchEmulationHint',
  'admin.channels.form.webSearchEmulationGlobalDisabled'
]
const requiredKeys = [...settingsKeys, ...accountKeys, ...channelKeys]

describe('webSearchEmulation locale parity', () => {
  it.each([
    ['zh', zh],
    ['de', de],
    ['fr', fr],
    ['ru', ru]
  ] as const)('%s includes all webSearchEmulation keys with matching placeholders', (locale, messages) => {
    for (const key of requiredKeys) {
      const enValue = getAtPath(en as Dict, key)
      const value = getAtPath(messages as Dict, key)
      expect(typeof value, `${locale}:${key}`).toBe('string')
      expect(String(value).trim(), `${locale}:${key}`).not.toBe('')
      expect(placeholders(String(value)), `${locale}:${key}`).toEqual(placeholders(String(enValue)))
    }
  })

  it.each([
    ['de', de],
    ['fr', fr],
    ['ru', ru]
  ] as const)('%s translates webSearchEmulation UI strings instead of leaving English text', (locale, messages) => {
    for (const key of accountKeys) {
      expect(getAtPath(messages as Dict, key), `${locale}:${key}`).not.toBe(getAtPath(en as Dict, key))
    }
    for (const key of channelKeys) {
      expect(getAtPath(messages as Dict, key), `${locale}:${key}`).not.toBe(getAtPath(en as Dict, key))
    }
  })

  it.each([
    ['en', en],
    ['zh', zh],
    ['de', de],
    ['fr', fr],
    ['ru', ru]
  ] as const)('%s keeps webSearchEmulation contract wording aligned across platforms and account types', (locale, messages) => {
    const desc = String(getAtPath(messages as Dict, 'admin.settings.webSearchEmulation.description'))
    expect(desc, `${locale}:description mentions Anthropic`).toContain('Anthropic')
    expect(desc, `${locale}:description mentions OpenAI`).toContain('OpenAI')
    expect(desc, `${locale}:description mentions web_search`).toContain('web_search')

    const hint = String(getAtPath(messages as Dict, 'admin.channels.form.webSearchEmulationHint'))
    expect(hint, `${locale}:hint keeps {platform}`).toContain('{platform}')
    expect(hint, `${locale}:hint mentions OAuth/setup-token`).toContain('OAuth/setup-token')
  })
})
