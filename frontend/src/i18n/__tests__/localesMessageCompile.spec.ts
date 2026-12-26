import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'

import de from '../locales/de'
import en from '../locales/en'
import fr from '../locales/fr'
import ru from '../locales/ru'
import zh from '../locales/zh'

// vue-i18n compiles messages at render time. An unescaped brace in a message
// (for example an inlined JSON sample such as {"user-agent": "..."}) produces
// a "Message compilation error: Invalid token in placeholder" when the message
// is rendered, while a production build stays completely silent about it.
// vue-i18n 11 reports that through console.error (9 threw), so this guard
// walks every string in every locale, asks the real vue-i18n compiler to
// translate it and captures both thrown errors and compiler diagnostics, so
// that class of bug fails here instead.
//
// Literal braces must be escaped as {'{'} / {'}'}, or the language-neutral
// sample text (JSON etc.) must live outside i18n.
function collectMessages(
  node: unknown,
  path: string,
  out: Array<{ path: string; message: string }>
): Array<{ path: string; message: string }> {
  if (typeof node === 'string') {
    out.push({ path, message: node })
    return out
  }
  if (Array.isArray(node)) {
    node.forEach((item, index) => collectMessages(item, `${path}[${index}]`, out))
    return out
  }
  if (node && typeof node === 'object') {
    for (const [key, value] of Object.entries(node as Record<string, unknown>)) {
      collectMessages(value, path ? `${path}.${key}` : key, out)
    }
  }
  return out
}

// Every leaf is registered under a single untranslated key: the goal is to run
// the message compiler over the string, not to check keys or interpolation.
function compileErrors(locale: string, messages: Record<string, unknown>): string[] {
  const leaves = collectMessages(messages, '', [])
  const i18n = createI18n({
    legacy: false,
    locale: 'en',
    messages: { en: Object.fromEntries(leaves.map((leaf, index) => [`m${index}`, leaf.message])) },
    missingWarn: false,
    fallbackWarn: false,
    warnHtmlMessage: false
  })

  const failures: string[] = []
  const originalError = console.error
  let current = ''
  console.error = (...args: unknown[]) => {
    failures.push(`${locale}.${current}: ${String(args[0]).split('\n')[0]}`)
  }
  try {
    leaves.forEach((leaf, index) => {
      current = leaf.path
      try {
        i18n.global.t(`m${index}`)
      } catch (error) {
        failures.push(`${locale}.${leaf.path}: ${(error as Error).message.split('\n')[0]}`)
      }
    })
  } finally {
    console.error = originalError
  }
  return failures
}

const locales = [
  ['de', de],
  ['en', en],
  ['fr', fr],
  ['ru', ru],
  ['zh-CN', zh]
] as const

const monitorMessagePaths = [
  ...collectMessages(en.channelStatus.quota, 'channelStatus.quota', []),
  ...collectMessages(en.admin.settings.features.channelMonitor, 'admin.settings.features.channelMonitor', [])
].map(({ path }) => path)

describe('channel monitor messages', () => {
  it.each(locales)('%s supplies all monitor settings and quota messages', (locale, messages) => {
    const composer = createI18n({ legacy: false, locale, messages: { [locale]: messages } }).global

    for (const path of monitorMessagePaths) {
      expect(composer.te(path, locale), path).toBe(true)
    }
    expect(composer.t('channelStatus.quota.resetsAt', { time: '12:30' })).toContain('12:30')
  })
})

describe('locale messages compile', () => {
  it.each(locales)('%s messages all compile without placeholder errors', (locale, messages) => {
    expect(compileErrors(locale, messages as unknown as Record<string, unknown>)).toEqual([])
  })

  it('detects an unescaped placeholder token (guard self-check)', () => {
    const bad = compileErrors('probe', { bad: '{"user-agent": "x"}' })
    expect(bad.length).toBeGreaterThan(0)
    expect(bad[0]).toContain('probe.bad')
    expect(compileErrors('probe', { bad: 'a {"x": 1} c' }).length).toBeGreaterThan(0)
    expect(compileErrors('probe', { good: "literal {'{'} x: 1 {'}'} and {name}" })).toEqual([])
  })
})
