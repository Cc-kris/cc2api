import type { Account } from '@/types'

export const GEMINI_OFFICIAL_API_HOST = 'generativelanguage.googleapis.com'
export const GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY = 'explicit_cache_upstream'
export const GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY = 'explicit_cache_upstream_max_ttl_seconds'
// Max whole seconds fitting Go int64 time.Duration(seconds) * time.Second without overflow.
export const GEMINI_EXPLICIT_CACHE_MAX_TTL_SECONDS = 9223372036

const RAW_URL_RE = /^([a-zA-Z][a-zA-Z0-9+.-]*):\/\/([^/?#]*)([^?#]*)(?:\?([^#]*))?(?:#.*)?$/
// RFC 3986 userinfo (strict): unescaped '@' and non-hex '%' escapes are rejected.
const VALID_USERINFO_RE = /^(?:[A-Za-z0-9\-._~:!$&'()*+,;=]|%[0-9A-Fa-f]{2})*$/
const ASCII_DIGITS_RE = /^\d+$/

/**
 * Mirrors Go net/url.Parse + strings.TrimRight(u.Path, "/") semantics:
 * - empty/whitespace base_url uses the official AI Studio endpoint
 * - does NOT collapse dot segments (/a/.. and /. remain non-empty paths -> false)
 * - percent-decodes path bytes (/%2F becomes // -> trimmed "" -> true)
 * - rejects any explicit non-empty port (including :443), non-https scheme, or non-empty query
 */
export function isOfficialGeminiApiBaseUrl(raw?: string | null): boolean {
  const trimmed = (raw ?? '').trim()
  if (!trimmed) return true
  if (/[\s\x00-\x1f\x7f]/.test(trimmed)) return false

  const match = RAW_URL_RE.exec(trimmed)
  if (!match) return false

  const [, scheme, authority, rawPath, rawQuery] = match
  if (scheme.toLowerCase() !== 'https') return false
  if (rawQuery !== undefined && rawQuery !== '') return false

  const atIdx = authority.lastIndexOf('@')
  if (atIdx >= 0) {
    const userinfo = authority.slice(0, atIdx)
    if (!VALID_USERINFO_RE.test(userinfo)) return false
  }
  const hostPort = atIdx >= 0 ? authority.slice(atIdx + 1) : authority
  if (!hostPort || hostPort.startsWith('[')) return false

  const colonIdx = hostPort.indexOf(':')
  let hostname = hostPort
  let port = ''
  if (colonIdx >= 0) {
    if (hostPort.indexOf(':', colonIdx + 1) >= 0) return false
    hostname = hostPort.slice(0, colonIdx)
    port = hostPort.slice(colonIdx + 1)
  }
  if (hostname.toLowerCase() !== GEMINI_OFFICIAL_API_HOST) return false
  if (port !== '') return false

  let decodedPath: string
  try {
    decodedPath = decodeURIComponent(rawPath)
  } catch {
    return false
  }
  return decodedPath.replace(/\/+$/, '') === ''
}

export function isGeminiThirdPartyApiKeyBaseUrl(raw?: string | null): boolean {
  return !isOfficialGeminiApiBaseUrl(raw)
}

/**
 * Only Gemini API Key accounts pointing at a custom (non-official) base URL
 * expose the explicit_cache_upstream toggle and optional max TTL override.
 * Official AI Studio API Key accounts support explicit caching automatically;
 * Vertex Service Account accounts support it natively; Vertex API Key accounts do not.
 */
export function canConfigureGeminiExplicitCacheUpstream(
  platform?: string | null,
  type?: string | null,
  baseUrl?: string | null
): boolean {
  return platform === 'gemini' && type === 'apikey' && isGeminiThirdPartyApiKeyBaseUrl(baseUrl)
}

/**
 * Mirrors backend IsGeminiExplicitCacheAccount while also supporting redacted DTOs
 * where api_key is stripped and presence is reported via credentials_status.has_api_key.
 */
export function isGeminiExplicitCacheSupportedAccount(
  account: Pick<Account, 'platform' | 'type' | 'credentials' | 'credentials_status'> | null | undefined
): boolean {
  if (!account || account.platform !== 'gemini') return false
  const creds = (account.credentials as Record<string, unknown> | undefined) ?? {}
  if (account.type === 'service_account') {
    return String(creds.auth_mode ?? '').trim() !== 'apikey'
  }
  if (account.type !== 'apikey') return false

  const hasRawKey = typeof creds.api_key === 'string' && creds.api_key.trim() !== ''
  const hasRedactedKey = account.credentials_status?.has_api_key === true
  if (!hasRawKey && !hasRedactedKey) return false

  const baseUrl = typeof creds.base_url === 'string' ? creds.base_url : ''
  return isOfficialGeminiApiBaseUrl(baseUrl) || creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY] === true
}

export type ParseGeminiExplicitCacheTTLResult =
  | { ok: true; value: number | null }
  | { ok: false }

/**
 * Parses explicit_cache_upstream_max_ttl_seconds strictly:
 * - empty/blank -> null (use global default)
 * - ASCII integer digits only (/^\d+$/), exact safe integer (no rounding loss such as
 *   9007199254740993), positive, and <= 9223372036 (Go time.Duration seconds limit)
 */
export function parseGeminiExplicitCacheMaxTTLSeconds(
  raw: string | number | null | undefined
): ParseGeminiExplicitCacheTTLResult {
  if (raw === null || raw === undefined) return { ok: true, value: null }
  if (typeof raw === 'number') {
    if (
      !Number.isSafeInteger(raw) ||
      raw <= 0 ||
      raw > GEMINI_EXPLICIT_CACHE_MAX_TTL_SECONDS
    ) {
      return { ok: false }
    }
    return { ok: true, value: raw }
  }
  const trimmed = String(raw).trim()
  if (!trimmed) return { ok: true, value: null }
  if (!ASCII_DIGITS_RE.test(trimmed)) return { ok: false }

  const canonical = trimmed.replace(/^0+(?=\d)/, '')
  const parsed = Number(canonical)
  if (
    !Number.isSafeInteger(parsed) ||
    String(parsed) !== canonical ||
    parsed <= 0 ||
    parsed > GEMINI_EXPLICIT_CACHE_MAX_TTL_SECONDS
  ) {
    return { ok: false }
  }
  return { ok: true, value: parsed }
}

export function readGeminiExplicitCacheSettings(
  credentials?: Record<string, unknown> | null
): { enabled: boolean; maxTtlSeconds: string; invalidMaxTtl: boolean } {
  if (!credentials) return { enabled: false, maxTtlSeconds: '', invalidMaxTtl: false }
  const enabled = credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY] === true
  const rawTTL = credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]
  if (rawTTL === null || rawTTL === undefined || (typeof rawTTL === 'string' && rawTTL.trim() === '')) {
    return { enabled, maxTtlSeconds: '', invalidMaxTtl: false }
  }
  const rawString = typeof rawTTL === 'number' || typeof rawTTL === 'string'
    ? String(rawTTL)
    : JSON.stringify(rawTTL)
  const parsed = parseGeminiExplicitCacheMaxTTLSeconds(
    typeof rawTTL === 'number' ? rawTTL : rawString
  )
  return {
    enabled,
    maxTtlSeconds: rawString,
    invalidMaxTtl: !parsed.ok
  }
}

/**
 * Writes or removes explicit_cache_upstream and explicit_cache_upstream_max_ttl_seconds
 * on the credentials payload. Returns false when maxTtlSeconds is invalid.
 */
export function applyGeminiExplicitCacheSettings(
  credentials: Record<string, unknown>,
  allowUpstream: boolean,
  enabled: boolean,
  maxTtlSeconds: string | number | null | undefined
): boolean {
  if (!allowUpstream || !enabled) {
    delete credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY]
    delete credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]
    return true
  }
  const parsed = parseGeminiExplicitCacheMaxTTLSeconds(maxTtlSeconds)
  if (!parsed.ok) return false
  credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY] = true
  if (parsed.value !== null) {
    credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY] = parsed.value
  } else {
    delete credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]
  }
  return true
}
