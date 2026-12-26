/**
 * Expiry badge tiers for admin proxies.
 *
 * Tiers are judged on the remaining time r = expires_at - now, in milliseconds:
 * - none:      no expires_at, so the proxy never expires and no badge is shown
 * - expired:   r <= 0. overdueDays counts whole days past expiry (0 under one day).
 * - under_day: 0 < r < 1 day. A proxy expiring 1ms from now is in this tier.
 * - days:      r >= 1 day. days counts whole days remaining.
 */

export const PROXY_EXPIRY_DAY_MS = 24 * 60 * 60 * 1000

export type ProxyExpiryBadge =
  | { tier: 'none' }
  | { tier: 'expired'; overdueDays: number }
  | { tier: 'under_day' }
  | { tier: 'days'; days: number }

export function proxyExpiryBadge(
  expiresAt: string | null | undefined,
  nowMs: number = Date.now()
): ProxyExpiryBadge {
  if (!expiresAt) {
    return { tier: 'none' }
  }
  const expiresMs = Date.parse(expiresAt)
  if (Number.isNaN(expiresMs)) {
    return { tier: 'none' }
  }

  const remainingMs = expiresMs - nowMs
  if (remainingMs <= 0) {
    return { tier: 'expired', overdueDays: Math.max(0, Math.floor(-remainingMs / PROXY_EXPIRY_DAY_MS)) }
  }
  if (remainingMs < PROXY_EXPIRY_DAY_MS) {
    return { tier: 'under_day' }
  }
  return { tier: 'days', days: Math.floor(remainingMs / PROXY_EXPIRY_DAY_MS) }
}

/** Converts a datetime-local input value (local wall time) to an RFC3339 UTC string, or null when empty. */
export function localDateTimeToRFC3339(value: string): string | null {
  if (!value) {
    return null
  }
  const ms = new Date(value).getTime()
  if (Number.isNaN(ms)) {
    return null
  }
  return new Date(ms).toISOString()
}

/** Formats an RFC3339 string as a datetime-local input value in local time, or '' when absent. */
export function rfc3339ToLocalDateTime(value: string | null | undefined): string {
  if (!value) {
    return ''
  }
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) {
    return ''
  }
  const pad = (n: number) => String(n).padStart(2, '0')
  return (
    `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}` +
    `T${pad(date.getHours())}:${pad(date.getMinutes())}`
  )
}
