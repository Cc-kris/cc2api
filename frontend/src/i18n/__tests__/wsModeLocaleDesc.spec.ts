import { describe, expect, it } from 'vitest'

import en from '../locales/en'
import zh from '../locales/zh'

describe('OpenAI WS mode locale descriptions', () => {
  it('documents the global v2 router requirement for account WS modes', () => {
    expect(zh.admin.accounts.openai.wsModeDesc).toContain('mode_router_v2_enabled=true')
    expect(en.admin.accounts.openai.wsModeDesc).toContain('mode_router_v2_enabled=true')
  })

  it('labels off and every selectable connection mode in both locales', () => {
    for (const [locale, openai] of [
      ['en', en.admin.accounts.openai],
      ['zh', zh.admin.accounts.openai]
    ] as const) {
      expect(openai.wsModeOff, `${locale} wsModeOff`).toContain('off')
      expect(openai.wsModeCtxPool, `${locale} wsModeCtxPool`).toContain('ctx_pool')
      expect(openai.wsModePassthrough, `${locale} wsModePassthrough`).toContain('passthrough')
      expect(openai.wsModeHttpBridge, `${locale} wsModeHttpBridge`).toContain('http_bridge')
      expect(openai.wsModeCtxPoolHint, `${locale} wsModeCtxPoolHint`).not.toHaveLength(0)
      expect(openai.wsModePassthroughHint, `${locale} wsModePassthroughHint`).not.toHaveLength(0)
      expect(openai.wsModeHttpBridgeHint, `${locale} wsModeHttpBridgeHint`).not.toHaveLength(0)
    }
  })

  it('keeps the flat wsMode keys in parity between locales', () => {
    const pick = (openai: Record<string, unknown>) =>
      Object.keys(openai)
        .filter((key) => key.startsWith('wsMode'))
        .sort()

    expect(pick(zh.admin.accounts.openai)).toEqual(pick(en.admin.accounts.openai))
  })
})
