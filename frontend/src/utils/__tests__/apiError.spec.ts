import { describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import { extractApiErrorMessage, extractI18nErrorMessage, hasI18nKey } from '@/utils/apiError'

describe('hasI18nKey (V08-T52 unified te fallback)', () => {
  it('accepts a key present only in the English fallback locale', () => {
    const te = vi.fn((key: string, locale?: string) => locale === 'en' && key === 'only.en')
    expect(hasI18nKey(te, 'only.en')).toBe(true)
  })

  it('rejects a key missing from both the active locale and English', () => {
    const te = vi.fn(() => false)
    expect(hasI18nKey(te, 'missing.key')).toBe(false)
  })

  it('tolerates a missing te function', () => {
    expect(hasI18nKey(undefined, 'any.key')).toBe(false)
  })
})

describe('extractI18nErrorMessage with a non-English active locale', () => {
  it('renders a key that only exists in English instead of falling back to the raw message', () => {
    const i18n = createI18n({
      legacy: false,
      locale: 'de',
      fallbackLocale: 'en',
      messages: { de: { payment: {} }, en: { payment: { errors: { LOCKED: 'Payment is locked' } } } }
    })
    const te = (key: string, locale?: string) =>
      i18n.global.te(key, locale ?? 'de')
    const t: ((key: string, params?: Record<string, unknown>) => string) & {
      te?: typeof te
    } = (key) => {
      const resolved = i18n.global.t(key)
      return resolved === key && !hasI18nKey(te, key) ? key : resolved
    }
    t.te = te

    const message = extractI18nErrorMessage(
      { reason: 'LOCKED', message: 'raw backend text' },
      t,
      'payment.errors',
      'fallback',
    )
    expect(message).toBe('Payment is locked')
  })
})

describe('extractApiErrorMessage (AC181 extraction & credential redaction)', () => {
  it('extracts safe top-level and nested message/error/detail strings', () => {
    expect(extractApiErrorMessage({ message: 'Top message' }, 'Fallback')).toBe('Top message')
    expect(extractApiErrorMessage({ error: 'Top error' }, 'Fallback')).toBe('Top error')
    expect(extractApiErrorMessage({ detail: 'Top detail' }, 'Fallback')).toBe('Top detail')
    expect(extractApiErrorMessage({ error: { message: 'Nested error message' } }, 'Fallback')).toBe('Nested error message')
    expect(extractApiErrorMessage({ message: { detail: 'Nested message detail' } }, 'Fallback')).toBe('Nested message detail')
    expect(extractApiErrorMessage({ response: { data: { detail: 'Legacy detail' } } }, 'Fallback')).toBe('Legacy detail')
    expect(extractApiErrorMessage({ response: { data: { error: { detail: 'Deep response detail' } } } }, 'Fallback')).toBe('Deep response detail')
  })

  it('never serializes objects or [object Object] into user-facing messages', () => {
    const cases: unknown[] = [
      {},
      { code: 500 },
      { message: { unexpected: 'value' } },
      { error: { code: 'BAD', info: { x: 1 } } },
      { response: { data: { foo: 'bar' } } },
      { message: '[object Object]' },
      ['not', 'a', 'string'],
      12345,
      null,
      undefined,
    ]
    for (const err of cases) {
      const result = extractApiErrorMessage(err, 'Safe fallback')
      expect(result).toBe('Safe fallback')
      expect(result).not.toContain('[object Object]')
      expect(result).not.toContain('{')
    }
  })

  it('handles circular error objects without throwing', () => {
    const circular: Record<string, unknown> = {}
    circular.error = circular
    expect(extractApiErrorMessage(circular, 'Fallback')).toBe('Fallback')
  })

  it.each([
    'Upstream failed with Bearer eyJhbGciOiJIUzI1NiJ9.abcdef123456',
    'Invalid key sk-ant-api03-secretvalue123',
    'Bad param api_key=sk-1234567890',
    'API key: abcdef123456789',
    'api key=abcdef123456789',
    'API-key: abcdef123456789',
    'access token: abcdef123456789',
    'refresh token: abcdef123456789',
    'id token=abcdef123456789',
    'session token: abcdef123456789',
    'session_token=abcdef123456789',
    'auth token: abcdef123456789',
    'secret key: abcdef123456789',
    'client secret: abcdef123456789',
    'Expired refresh_token=rt_super_secret_token',
    'Login failed password=hunter2password',
    'Header error Authorization: Bearer abcdef123456',
    'Failed with token=tok_secret_value',
    'Cookie: session=secretvalue123',
  ])('redacts credential-bearing text to localized fallback: %s', (secretText) => {
    expect(extractApiErrorMessage({ message: secretText }, '操作失败')).toBe('操作失败')
    expect(extractApiErrorMessage({ response: { data: { detail: secretText } } }, 'Operation failed')).toBe('Operation failed')
    expect(extractApiErrorMessage(new Error(secretText), '操作失败')).toBe('操作失败')
    expect(extractApiErrorMessage(secretText, 'Operation failed')).toBe('Operation failed')
  })

  it.each([
    [{ api_key: 'sk-12345678', message: 'Upstream failed' }],
    [{ error: { message: 'Auth failed', token: 'tok-abc' } }],
    [{ response: { data: { detail: 'Bad secret', secret: 'xyz' } } }],
    [{ response: { data: { message: 'Denied', password: 'pw' } } }],
    [{ error: { authorization: 'Bearer abcdef123456', message: 'Forbidden' } }],
    [{ error: { credentials: { client_secret: 'shh' }, message: 'Invalid' } }],
  ])('falls back safely when error object contains sensitive keys: %j', (payload) => {
    expect(extractApiErrorMessage(payload, '创建分组失败')).toBe('创建分组失败')
    expect(extractApiErrorMessage(payload, 'Failed to create group')).toBe('Failed to create group')
  })

  it('does not falsely trigger on axios config.headers.Authorization for a safe response message', () => {
    const axiosErr = {
      message: 'Group name already exists',
      config: { headers: { Authorization: 'Bearer eyJhbGciOiJIUzI1NiJ9.token' } },
      response: { status: 409, data: { detail: 'Group name already exists' } },
    }
    expect(extractApiErrorMessage(axiosErr, 'Failed to create group')).toBe('Group name already exists')
  })

  it('keeps normal non-credential messages mentioning token/password concepts', () => {
    expect(extractApiErrorMessage({ message: 'Invalid token' }, 'Fallback')).toBe('Invalid token')
    expect(extractApiErrorMessage({ message: 'Password must be at least 8 characters' }, 'Fallback')).toBe('Password must be at least 8 characters')
    expect(extractApiErrorMessage({ message: 'Bearer token is missing' }, 'Fallback')).toBe('Bearer token is missing')
    expect(extractApiErrorMessage({ message: 'Invalid API key' }, 'Fallback')).toBe('Invalid API key')
    expect(extractApiErrorMessage({ message: 'API key quota exceeded' }, 'Fallback')).toBe('API key quota exceeded')
    expect(extractApiErrorMessage({ message: 'Access token expired' }, 'Fallback')).toBe('Access token expired')
    expect(extractApiErrorMessage({ message: 'Invalid token limit' }, 'Fallback')).toBe('Invalid token limit')
    expect(extractApiErrorMessage({ message: 'API key is required' }, 'Fallback')).toBe('API key is required')
    expect(extractApiErrorMessage({ message: 'API 密钥已过期' }, 'Fallback')).toBe('API 密钥已过期')
  })

  it('supports Chinese and English fallback localization via extractI18nErrorMessage', () => {
    const zh = createI18n({ legacy: false, locale: 'zh', messages: { zh: { admin: { groups: { failedToCreate: '创建分组失败' } } } } })
    const en = createI18n({ legacy: false, locale: 'en', messages: { en: { admin: { groups: { failedToCreate: 'Failed to create group' } } } } })
    const secretErr = { code: 'UNKNOWN', message: 'api_key=sk-secret-123456' }

    expect(extractI18nErrorMessage(secretErr, zh.global.t, 'admin.groups.errors', zh.global.t('admin.groups.failedToCreate'))).toBe('创建分组失败')
    expect(extractI18nErrorMessage(secretErr, en.global.t, 'admin.groups.errors', en.global.t('admin.groups.failedToCreate'))).toBe('Failed to create group')
  })
})
