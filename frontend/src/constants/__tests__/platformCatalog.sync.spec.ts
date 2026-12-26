import { describe, expect, it } from 'vitest'
import {
  SUPPORTED_CHANNEL_WEB_SEARCH_PLATFORMS,
  supportsChannelWebSearchEmulation,
  supportsUpstreamModelSync,
  supportsPricingModelSync,
} from '@/constants/platformCatalog'

describe('platform model sync capabilities', () => {
  it('offers upstream model sync only for platforms the backend dispatches', () => {
    for (const platform of ['anthropic', 'openai', 'gemini', 'antigravity', 'grok']) {
      expect(supportsUpstreamModelSync(platform)).toBe(true)
    }
    expect(supportsUpstreamModelSync('deepseek')).toBe(false)
    expect(supportsUpstreamModelSync('unknown')).toBe(false)
  })

  it('offers pricing model sync only when the catalog declares a provider', () => {
    expect(supportsPricingModelSync('openai')).toBe(true)
    expect(supportsPricingModelSync('unknown')).toBe(false)
  })

  it('matches the backend channel web search emulation platform allowlist', () => {
    expect([...SUPPORTED_CHANNEL_WEB_SEARCH_PLATFORMS]).toEqual(['anthropic', 'openai'])
    expect(supportsChannelWebSearchEmulation('anthropic')).toBe(true)
    expect(supportsChannelWebSearchEmulation('openai')).toBe(true)
    expect(supportsChannelWebSearchEmulation(' OpenAI ')).toBe(true)
    for (const platform of ['zhipu', 'kimi', 'deepseek', 'gemini', 'grok', 'antigravity', 'command_code', 'minimax', 'unknown', '', null, undefined]) {
      expect(supportsChannelWebSearchEmulation(platform)).toBe(false)
    }
  })
})
