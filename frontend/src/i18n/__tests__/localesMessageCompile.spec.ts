import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'

import de from '../locales/de'
import en from '../locales/en'
import fr from '../locales/fr'
import ru from '../locales/ru'
import zh from '../locales/zh'

// vue-i18n compiles messages at render time. An unescaped brace in a message
// (for example an inlined JSON sample such as {"user-agent": "..."}) throws
// "Invalid token in placeholder" when rendered and takes down the whole
// component tree, while a production build stays completely silent about it.
// This guard walks every string in every locale and asks the real vue-i18n
// compiler to translate it, so that class of bug fails here instead.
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
  leaves.forEach((leaf, index) => {
    try {
      i18n.global.t(`m${index}`)
    } catch (error) {
      failures.push(`${locale}.${leaf.path}: ${(error as Error).message.split('\n')[0]}`)
    }
  })
  return failures
}

describe('locale messages compile', () => {
  it.each([
    ['de', de],
    ['en', en],
    ['fr', fr],
    ['ru', ru],
    ['zh', zh]
  ] as const)('%s messages all compile without placeholder errors', (locale, messages) => {
    expect(compileErrors(locale, messages as unknown as Record<string, unknown>)).toEqual([])
  })

  it('detects an unescaped placeholder token (guard self-check)', () => {
    expect(compileErrors('probe', { bad: '{"user-agent": "x"}' })).toHaveLength(1)
    expect(compileErrors('probe', { good: "literal {'{'} x: 1 {'}'} and {name}" })).toEqual([])
  })
})
