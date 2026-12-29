import { describe, expect, it } from 'vitest'
import {
  GEMINI_EXPLICIT_CACHE_MAX_TTL_SECONDS,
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
  it.each([
    ['', true],
    [null, true],
    ['   ', true],
    ['https://generativelanguage.googleapis.com', true],
    ['https://generativelanguage.googleapis.com/', true],
    ['https://generativelanguage.googleapis.com///', true],
    ['https://generativelanguage.googleapis.com/%2F', true],
    ['https://generativelanguage.googleapis.com/%2f', true],
    ['https://generativelanguage.googleapis.com#frag', true],
    ['https://generativelanguage.googleapis.com?', true],
    ['https://generativelanguage.googleapis.com/a/..', false],
    ['https://generativelanguage.googleapis.com/.', false],
    ['https://generativelanguage.googleapis.com:443', false],
    ['https://generativelanguage.googleapis.com/v1beta', false],
    ['https://generativelanguage.googleapis.com?foo=bar', false],
    ['https://generativelanguage.googleapis.com/%ZZ', false],
    ['http://generativelanguage.googleapis.com', false],
    ['https://relay.example.com', false],
    ['https://@generativelanguage.googleapis.com', true],
    ['https://user:pass@generativelanguage.googleapis.com', true],
    ['https://user%40name@generativelanguage.googleapis.com', true],
    ['https://user@name@generativelanguage.googleapis.com', false],
    ['https://user name@generativelanguage.googleapis.com', false],
    ['https://user%ZZ@generativelanguage.googleapis.com', false],
    ['https://user[1]@generativelanguage.googleapis.com', false]
  ])('matches Go url.Parse parity for official base URL %s -> %s', (input, expected) => {
    expect(isOfficialGeminiApiBaseUrl(input)).toBe(expected)
    expect(isGeminiThirdPartyApiKeyBaseUrl(input)).toBe(!expected)
  })

  it('only exposes explicit_cache_upstream toggle for third-party Gemini API key accounts', () => {
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'apikey', 'https://relay.example.com')).toBe(true)
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'apikey', 'https://generativelanguage.googleapis.com/a/..')).toBe(true)
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'apikey', 'https://generativelanguage.googleapis.com/%2F')).toBe(false)
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'apikey', '')).toBe(false)
    expect(canConfigureGeminiExplicitCacheUpstream('gemini', 'service_account', 'https://relay.example.com')).toBe(false)
    expect(canConfigureGeminiExplicitCacheUpstream('openai', 'apikey', 'https://relay.example.com')).toBe(false)
  })

  it('mirrors backend IsGeminiExplicitCacheAccount including API key & redacted status checks', () => {
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: { api_key: 'k' }
      })
    ).toBe(true)
    // Missing or whitespace-only API key without redacted has_api_key must be rejected.
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: {}
      })
    ).toBe(false)
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: { api_key: '   ' }
      })
    ).toBe(false)
    // Redacted DTO with credentials_status.has_api_key=true must be supported.
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: {},
        credentials_status: { has_api_key: true }
      })
    ).toBe(true)
    expect(
      isGeminiExplicitCacheSupportedAccount({
        platform: 'gemini',
        type: 'apikey',
        credentials: {},
        credentials_status: { has_api_key: false }
      })
    ).toBe(false)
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
          base_url: 'https://relay.example.com',
          [GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]: true
        },
        credentials_status: { has_api_key: true }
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

  it('strictly enforces ASCII positive integer TTL seconds within Go Duration range', () => {
    expect(parseGeminiExplicitCacheMaxTTLSeconds('')).toEqual({ ok: true, value: null })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('   ')).toEqual({ ok: true, value: null })
    expect(parseGeminiExplicitCacheMaxTTLSeconds(null)).toEqual({ ok: true, value: null })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('1800')).toEqual({ ok: true, value: 1800 })
    expect(parseGeminiExplicitCacheMaxTTLSeconds(3600)).toEqual({ ok: true, value: 3600 })
    expect(parseGeminiExplicitCacheMaxTTLSeconds(String(GEMINI_EXPLICIT_CACHE_MAX_TTL_SECONDS))).toEqual({
      ok: true,
      value: 9223372036
    })
    expect(parseGeminiExplicitCacheMaxTTLSeconds(9223372036)).toEqual({
      ok: true,
      value: 9223372036
    })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('9223372037')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds(9223372037)).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('9007199254740993')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('1.0000000000000001')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('0')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('-60')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('12.5')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('1e3')).toEqual({ ok: false })
    expect(parseGeminiExplicitCacheMaxTTLSeconds('abc')).toEqual({ ok: false })
  })

  it('reads anomalous historical TTL without silently truncating it', () => {
    expect(
      readGeminiExplicitCacheSettings({
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]: true,
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]: 1800
      })
    ).toEqual({ enabled: true, maxTtlSeconds: '1800', invalidMaxTtl: false })

    expect(
      readGeminiExplicitCacheSettings({
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]: true,
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]: 12.5
      })
    ).toEqual({ enabled: true, maxTtlSeconds: '12.5', invalidMaxTtl: true })

    expect(
      readGeminiExplicitCacheSettings({
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]: true,
        [GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]: '9223372037'
      })
    ).toEqual({ enabled: true, maxTtlSeconds: '9223372037', invalidMaxTtl: true })

    const creds: Record<string, unknown> = { base_url: 'https://relay.example.com' }
    expect(applyGeminiExplicitCacheSettings(creds, true, true, '7200')).toBe(true)
    expect(creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]).toBe(true)
    expect(creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]).toBe(7200)

    expect(applyGeminiExplicitCacheSettings(creds, true, true, '')).toBe(true)
    expect(creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]).toBe(true)
    expect(creds).not.toHaveProperty(GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY)

    expect(applyGeminiExplicitCacheSettings(creds, true, true, '9223372037')).toBe(false)

    expect(applyGeminiExplicitCacheSettings(creds, true, false, '3600')).toBe(true)
    expect(creds).not.toHaveProperty(GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY)
    expect(creds).not.toHaveProperty(GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY)
  })
})
