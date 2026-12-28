import type { Account } from '@/types'

export const GEMINI_OFFICIAL_API_HOST = 'generativelanguage.googleapis.com'
export const GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY = 'explicit_cache_upstream'
export const GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY = 'explicit_cache_upstream_max_ttl_seconds'

const EXPLICIT_PORT_RE = /^https:\/\/[^/?#:]+:\d+/i
const POSITIVE_DECIMAL_RE = /^(?:\d+(?:\.\d+)?|\.\d+)$/

/**
 * Mirrors backend isOfficialGeminiAPIBaseURL: empty base_url uses the official
 * AI Studio endpoint; otherwise scheme must be https, host must be
 * generativelanguage.googleapis.com, no explicit port, empty/root path, and no query.
 */
export function isOfficialGeminiApiBaseUrl(raw?: string | null): boolean {
  const trimmed = (raw ?? '').trim()
  if (!trimmed) return true
  if (EXPLICIT_PORT_RE.test(trimmed)) return false
  try {
    const parsed = new URL(trimmed)
    const path = parsed.pathname.replace(/\/+$/, '')
    return (
      parsed.protocol === 'https:' &&
      parsed.hostname.toLowerCase() === GEMINI_OFFICIAL_API_HOST &&
      parsed.port === '' &&
      path === '' &&
      parsed.search === ''
    )
  } catch {
    return false
  }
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
 * Mirrors backend IsGeminiExplicitCacheAccount.
 */
export function isGeminiExplicitCacheSupportedAccount(
  account: Pick<Account, 'platform' | 'type' | 'credentials'> | null | undefined
): boolean {
  if (!account || account.platform !== 'gemini') return false
  const creds = (account.credentials as Record<string, unknown> | undefined) ?? {}
  if (account.type === 'service_account') {
    return String(creds.auth_mode ?? '').trim() !== 'apikey'
  }
  if (account.type !== 'apikey') return false
  const baseUrl = typeof creds.base_url === 'string' ? creds.base_url : ''
  return isOfficialGeminiApiBaseUrl(baseUrl) || creds[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY] === true
}

export type ParseGeminiExplicitCacheTTLResult =
  | { ok: true; value: number | null }
  | { ok: false }

/**
 * Parses explicit_cache_upstream_max_ttl_seconds:
 * - empty/blank -> null (use global default)
 * - positive finite integer seconds -> number
 * - zero, negative, fractional, non-finite, or non-numeric -> invalid
 */
export function parseGeminiExplicitCacheMaxTTLSeconds(
  raw: string | number | null | undefined
): ParseGeminiExplicitCacheTTLResult {
  if (raw === null || raw === undefined) return { ok: true, value: null }
  const trimmed = String(raw).trim()
  if (!trimmed) return { ok: true, value: null }
  if (!POSITIVE_DECIMAL_RE.test(trimmed)) return { ok: false }
  const parsed = Number(trimmed)
  if (!Number.isFinite(parsed) || parsed <= 0 || !Number.isInteger(parsed)) {
    return { ok: false }
  }
  return { ok: true, value: parsed }
}

export function readGeminiExplicitCacheSettings(
  credentials?: Record<string, unknown> | null
): { enabled: boolean; maxTtlSeconds: string } {
  if (!credentials) return { enabled: false, maxTtlSeconds: '' }
  const enabled = credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_KEY] === true
  const rawTTL = credentials[GEMINI_EXPLICIT_CACHE_UPSTREAM_MAX_TTL_KEY]
  if (rawTTL === null || rawTTL === undefined || rawTTL === '') {
    return { enabled, maxTtlSeconds: '' }
  }
  const parsed = Number(rawTTL)
  if (!Number.isFinite(parsed) || parsed <= 0) {
    return { enabled, maxTtlSeconds: '' }
  }
  return { enabled, maxTtlSeconds: String(Math.trunc(parsed)) }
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
