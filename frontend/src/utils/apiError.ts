/**
 * Centralized API error message extraction
 *
 * The API client interceptor rejects with a plain object: { status, code, message, error }
 * This utility extracts the user-facing message from any error shape.
 */

interface ApiErrorLike {
  status?: number
  code?: number | string
  message?: unknown
  error?: unknown
  detail?: unknown
  reason?: string
  metadata?: Record<string, unknown>
  response?: {
    data?: unknown
  }
}

const REDACTED = Symbol('redacted')
const MAX_ERROR_DEPTH = 5

const SENSITIVE_KEY_PATTERN =
  /(?:^|[_-])(api[_-]?key|access[_-]?token|refresh[_-]?token|id[_-]?token|auth[_-]?token|token|secret|client[_-]?secret|password|passwd|pwd|authorization|credentials?|cookie|set[_-]?cookie|private[_-]?key)(?:$|[_-])/i

const SENSITIVE_TEXT_PATTERNS: RegExp[] = [
  /\bbearer\s+(?!is\b|was\b|not\b|missing\b|required\b|invalid\b|expired\b|header\b|token\b|auth\b|authentication\b|format\b)[A-Za-z0-9._~+/=-]{6,}/i,
  /\bsk-[A-Za-z0-9_-]{6,}\b/,
  /\b(?:api[ _-]?key|access[ _-]?token|refresh[ _-]?token|id[ _-]?token|auth[ _-]?token|session[ _-]?token|client[ _-]?secret|secret[ _-]?key|secret|password|passwd|pwd|credentials?|token|x-api-key|x-auth-token|cookie|set-cookie)\s*[:=]\s*\S+/i,
  /\bauthorization\s*[:=]\s*\S+/i,
  /\bbasic\s+[A-Za-z0-9+/=]{8,}/i,
  /\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}/,
  /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{10,}\b/,
  /\bAKIA[0-9A-Z]{16}\b/,
]

function containsSensitiveText(value: string): boolean {
  return SENSITIVE_TEXT_PATTERNS.some((pattern) => pattern.test(value))
}

function hasSensitiveKeys(obj: Record<string, unknown>, skipAxiosMeta = false): boolean {
  for (const key of Object.keys(obj)) {
    if (skipAxiosMeta && (key === 'config' || key === 'request' || key === 'response')) {
      continue
    }
    if (SENSITIVE_KEY_PATTERN.test(key)) {
      const value = obj[key]
      if (value !== undefined && value !== null && value !== '') {
        return true
      }
    }
  }
  return false
}

function sanitizeErrorString(value: string): string | typeof REDACTED | undefined {
  const trimmed = value.trim()
  if (!trimmed || trimmed === '[object Object]') return undefined
  if (containsSensitiveText(trimmed)) return REDACTED
  return trimmed
}

function extractSafeString(
  value: unknown,
  seen: WeakSet<object>,
  depth = 0,
  skipAxiosMeta = false,
): string | typeof REDACTED | undefined {
  if (typeof value === 'string') {
    return sanitizeErrorString(value)
  }
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return undefined
  }
  if (depth >= MAX_ERROR_DEPTH || seen.has(value)) {
    return undefined
  }
  seen.add(value)
  const obj = value as Record<string, unknown>

  if (hasSensitiveKeys(obj, skipAxiosMeta)) {
    return REDACTED
  }

  for (const field of ['message', 'error', 'detail'] as const) {
    if (!(field in obj)) continue
    const extracted = extractSafeString(obj[field], seen, depth + 1)
    if (extracted === REDACTED) return REDACTED
    if (typeof extracted === 'string') return extracted
  }

  return undefined
}

/**
 * Extract the error code from an API error object.
 *
 * Prefers the string `reason` (e.g. "PAYMENT_PROVIDER_MISCONFIGURED") over the
 * numeric HTTP `code`, because reason is granular enough to drive i18n lookup
 * while HTTP code is not.
 */
export function extractApiErrorCode(err: unknown): string | undefined {
  if (!err || typeof err !== 'object') return undefined
  const e = err as ApiErrorLike
  const code = e.reason ?? e.code ?? (
    e.response?.data && typeof e.response.data === 'object'
      ? (e.response.data as { code?: number | string }).code
      : undefined
  )
  return code != null ? String(code) : undefined
}

/**
 * Extract metadata (interpolation params) from an API error object.
 * Backend errors carry `metadata` with template variables that fill i18n placeholders.
 */
export function extractApiErrorMetadata(err: unknown): Record<string, unknown> | undefined {
  if (!err || typeof err !== 'object') return undefined
  const e = err as ApiErrorLike
  return e.metadata
}

type TranslateFn = (key: string, params?: Record<string, unknown>) => string
type TranslateWithExistsFn = TranslateFn & { te?: (key: string, locale?: string) => boolean }

/**
 * Check a message key against the active locale and the English fallback locale.
 *
 * vue-i18n v11 `te(key)` only inspects the active locale, while de/fr/ru omit
 * admin-only keys that `fallbackLocale: 'en'` still renders. Every `te` guard in
 * this app must therefore use this helper (V08-T52 unified fallback policy).
 */
export function hasI18nKey(te: TranslateWithExistsFn['te'], key: string): boolean {
  if (typeof te !== 'function') return false
  return te(key) || te(key, 'en')
}

/**
 * Translate a value via i18n if a matching key exists, otherwise return the original.
 * Example: "certSerial" → t('admin.settings.payment.field_certSerial') → "证书序列号".
 */
function tryTranslate(t: TranslateFn, key: string, fallback: string): string {
  const translated = t(key)
  if (translated === key) return fallback
  const te = (t as TranslateWithExistsFn).te
  if (!hasI18nKey(te, key)) return fallback
  return translated
}

/**
 * Replace raw config field names in metadata (e.g. "certSerial") with their
 * localized UI labels (e.g. "证书序列号"), using the provider-config field i18n namespace.
 * Handles both single `key` and `/`-joined `keys` patterns used by wxpay errors.
 */
function localizeMetadata(metadata: Record<string, unknown>, t: TranslateFn): Record<string, unknown> {
  const out: Record<string, unknown> = { ...metadata }
  if (typeof out.key === 'string') {
    out.key = tryTranslate(t, `admin.settings.payment.field_${out.key}`, out.key)
  }
  if (typeof out.keys === 'string') {
    out.keys = out.keys
      .split('/')
      .map(k => tryTranslate(t, `admin.settings.payment.field_${k}`, k))
      .join(' / ')
  }
  return out
}

/**
 * Extract a localized error message from an API error by looking up
 * `<namespace>.<REASON>` in i18n and substituting metadata as placeholders.
 *
 * Config-field names in metadata (`key` / `keys`) are automatically translated
 * to their UI labels before substitution, so error messages read like
 * "缺少必填项：证书序列号" instead of "缺少必填项：certSerial".
 *
 * @param err      - The caught error
 * @param t        - Vue i18n translate function
 * @param namespace- i18n key prefix, e.g. "payment.errors"
 * @param fallback - Fallback key or plain string if no localized mapping exists
 */
export function extractI18nErrorMessage(
  err: unknown,
  t: TranslateFn,
  namespace: string,
  fallback: string,
): string {
  const code = extractApiErrorCode(err)
  if (code) {
    const key = `${namespace}.${code}`
    const rawMetadata = extractApiErrorMetadata(err) ?? {}
    const metadata = localizeMetadata(rawMetadata, t)
    const translated = t(key, metadata)
    // Vue i18n returns the key itself when missing; detect that and fall back.
    if (translated !== key) return translated
    // If the framework exposes `te`, use it to double-check (active locale + en fallback).
    const te = (t as TranslateWithExistsFn).te
    if (hasI18nKey(te, key)) return translated
  }
  return extractApiErrorMessage(err, fallback)
}

/**
 * Extract a displayable error message from an API error.
 *
 * @param err - The caught error (unknown type)
 * @param fallback - Fallback message if none can be extracted (use t('common.error') or similar)
 * @param i18nMap - Optional map of error codes to i18n translated strings
 */
export function extractApiErrorMessage(
  err: unknown,
  fallback = 'Unknown error',
  i18nMap?: Record<string, string>,
): string {
  if (!err) return fallback

  // Try i18n mapping by error code first
  if (i18nMap) {
    const code = extractApiErrorCode(err)
    if (code && i18nMap[code]) return i18nMap[code]
  }

  // Direct string error (still sanitized for credentials)
  if (typeof err === 'string') {
    const sanitized = sanitizeErrorString(err)
    return typeof sanitized === 'string' ? sanitized : fallback
  }

  // Standard Error
  if (err instanceof Error) {
    const sanitized = sanitizeErrorString(err.message)
    return typeof sanitized === 'string' ? sanitized : fallback
  }

  // Plain object from API client interceptor or axios response
  if (typeof err === 'object' && err !== null && !Array.isArray(err)) {
    const seen = new WeakSet<object>()
    const top = extractSafeString(err, seen, 0, true)
    if (top === REDACTED) return fallback
    if (typeof top === 'string') return top

    const e = err as ApiErrorLike
    if (e.response?.data !== undefined) {
      const data = e.response.data
      if (typeof data === 'string') {
        const sanitized = sanitizeErrorString(data)
        return typeof sanitized === 'string' ? sanitized : fallback
      }
      if (data && typeof data === 'object' && !Array.isArray(data)) {
        const obj = data as Record<string, unknown>
        if (hasSensitiveKeys(obj)) return fallback
        for (const field of ['detail', 'message', 'error'] as const) {
          if (!(field in obj)) continue
          const nested = extractSafeString(obj[field], seen, 1)
          if (nested === REDACTED) return fallback
          if (typeof nested === 'string') return nested
        }
      }
    }
  }

  // Never stringify arbitrary objects/primitives into user-facing prompts
  return fallback
}
