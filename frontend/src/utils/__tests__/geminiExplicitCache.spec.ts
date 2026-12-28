import { describe, expect, it } from 'vitest'
import {
  GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY,
  GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY,
  applyGeminiExplicitCacheSettings,
  canConfigureGeminiExplicitCacheUpstream,
  isGeminiExplicitCacheSupportedAccount,
  isGeminiThirdPartyApiKeyBaseUrl,
  isOfficialGeminiApiBaseUrl,
  parseGeminiExplicitCacheMaxTTLSeconds,
  readGeminiExplicitCacheSettings
} from '../geminiExplicitCache'

describe('geminiExplicitCache', () => {
  it('distinguishes official AI Studio base URLs from third-party upstreams', () => {
    expect(isOfficialGeminiApiBaseUrl('')).toBe(true)
    expect(isOfficialGeminiApiBaseUrl(null)).toBe(true)
    expect(isOfficialGeminiApiBaseUrl('https://generativelanguage.googleapis.com')).toBe(true)
    expect(isOfficialGeminiApiBaseUrl('https://generativelanguage.googleapis.com/')).toBe(true)
    expect(isOfficialGeminiApiBaseUrl('https://generativelanguage.googleapis.com:443')).toBe(false)
    expect(isOfficialGeminiApiBaseUrl('https://generativelanguage.googleapis.com/v1beta')).toBe(false)
    expect(isOfficialGeminiApiBaseUrl('https://generativelanguage.googleapis.com?foo=bar')).toBe(false)
    expect(isOfficialGeminiApiBaseUrl('http://generativelanguage.googleapis.com')).toBe(false)
    expect(isOfficialGeminiApiBaseUrl('https://relay.example.com')).toBe(false)
    expect(isGeminiThirdPartyApiKeyBaseUrl('https://relay.example.com')).toBe(true)
    expect(isGeminiThirdPartyApiKeyBaseUrl('')).toBe(false)
  })

  it('only exposes explicit_cache_upstream toggle for third-party Gemini API key accounts', () => {
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'apikey', 'https://relay.example.com')).toBe(true)
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'apikey', 'https://generativelanguage.googleapis.com')).toBe(false)
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'apikey', '')).toBe(false)
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'service_account', 'https://relay.example.com')).toBe(false)
    expect(canConfigureGeminiExplicitCacheUpstream('openai', 'apikey', 'https://relay.example.com')).toBe(false)
  })

  it('mirrors backend IsGeminiExplicitCacheAccount eligibility', () => {
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: { api_key: 'k' }
      })
    ).toBe(true)
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: { api_key: 'k', base_url: 'https://relay.example.com' }
      })
    ).toBe(false)
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: {
          api_key: 'k',
          base_url: 'https://relay.example.com',
          [GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]: true
        }
      })
    ).toBe(true)
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'service_account',
        credentials: { project_id: 'demo' }
      })
    ).toBe(true)
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'service_account',
        credentials: { auth_mode: 'apikey', api_key: 'k' }
      })
    ).toBe(false)
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'anthropic',
        type: 'apikey',
        credentials: { api_key: 'k' }
      })
    ).toBe(false)
  })

  it('parses optional positive integer TTL seconds strictly', () => {
    expect(parseGeminiExplicitCacheMaxTTLSeconds('')).toEqual({ ok: true, value: null })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('   ')).toEqual({ ok: true, value: null })
    expect(parseGeminiExplicitCacheMaxTTLSeconds(null)).toEqual({ ok: true, value: null })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('1800')).toEqual({ ok: true, value: 1800 })
    expect(parseGeminiExplicitCacheMaxTTLSeconds(3600)).toEqual({ ok: true, value: 3600 })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('0')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('-60')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('12.5')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('abc')).toEqual({ ok: false })
  })

  it('reads and applies explicit cache credentials cleanly', () => {
    expect(
      readGeminiExplicitCacheSettings({
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]: true,
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]: 1800
      })
    ).toEqual({ enabled: true, maxTtlSeconds: '1800' })

    const creds: Record<string, unknown> = { base_url: 'https://relay.example.com' }
    expect(applyGeminiExplicitCacheSettings(creds, true, true, '7200')).toBe(true)
    expect(creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]).toBe(true)
    expect(creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]).toBe(7200)

    expect(applyGeminiExplicitCacheSettings(creds, true, true, '')).toBe(true)
    expect(creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]).toBe(true)
    expect(creds).not.toHaveProperty(GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY)

    expect(applyGeminiExplicitCacheSettings(creds, true, true, '0')).toBe(false)

    expect(applyGeminiExplicitCacheSettings(creds, true, false, '3600')).toBe(true)
    expect(creds).not.toHaveProperty(GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY)
    expect(creds).not.toHaveProperty(GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY)
  })
})
