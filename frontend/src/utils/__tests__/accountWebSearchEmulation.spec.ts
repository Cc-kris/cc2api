import { describe, expect, it } from 'vitest'
import {
  readAccountWebSearchEmulation,
  supportsAccountWebSearchEmulation,
  writeAccountWebSearchEmulation
} from '../accountWebSearchEmulation'

describe('accountWebSearchEmulation', () => {
  it.each([
    ['openai', 'apikey', true],
    ['anthropic', 'apikey', true],
    ['openai', 'oauth', false],
    ['openai', 'setup-token', false],
    ['anthropic', 'oauth', false],
    ['anthropic', 'setup-token', false],
    ['gemini', 'apikey', false],
    ['grok', 'apikey', false],
    [undefined, 'apikey', false],
    ['openai', undefined, false],
    [undefined, undefined, false]
  ] as const)('supportsAccountWebSearchEmulation(%s, %s) === %s', (platform, type, expected) => {
    expect(supportsAccountWebSearchEmulation(platform, type)).toBe(expected)
  })

  it.each([
    ['default', 'default'],
    ['enabled', 'enabled'],
    ['disabled', 'disabled'],
    [true, 'enabled'],
    [false, 'default'],
    [undefined, 'default'],
    [null, 'default'],
    ['', 'default'],
    ['unknown', 'default'],
    [123, 'default']
  ] as const)('readAccountWebSearchEmulation(%j) === %s', (raw, expected) => {
    expect(readAccountWebSearchEmulation(raw)).toBe(expected)
  })

  it('round-trips default, enabled, and disabled modes while preserving unrelated keys', () => {
    const extra: Record<string, unknown> = { unrelated: 'keep' }

    writeAccountWebSearchEmulation(extra, 'enabled')
    expect(extra).toEqual({ unrelated: 'keep', web_search_emulation: 'enabled' })
    expect(readAccountWebSearchEmulation(extra.web_search_emulation)).toBe('enabled')

    writeAccountWebSearchEmulation(extra, 'disabled')
    expect(extra).toEqual({ unrelated: 'keep', web_search_emulation: 'disabled' })
    expect(readAccountWebSearchEmulation(extra.web_search_emulation)).toBe('disabled')

    writeAccountWebSearchEmulation(extra, 'default')
    expect(extra).toEqual({ unrelated: 'keep' })
    expect(extra).not.toHaveProperty('web_search_emulation')
    expect(readAccountWebSearchEmulation(extra.web_search_emulation)).toBe('default')
  })
})
