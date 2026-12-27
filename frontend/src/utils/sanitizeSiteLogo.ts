import { sanitizeUrl } from '@/utils/url'

export const DEFAULT_SITE_LOGO = '/logo.png'

const UNSAFE_SVG_PATTERN =
  /<\s*(?:script|foreignobject|iframe|object|embed)\b|\bon[a-z]+\s*=|javascript\s*:|vbscript\s*:/i

function isSafeSvgDataUrl(value: string): boolean {
  const commaIndex = value.indexOf(',')
  if (commaIndex === -1) return false

  const header = value.slice(0, commaIndex).toLowerCase()
  const payload = value.slice(commaIndex + 1)
  if (!payload) return false

  let decoded = ''
  try {
    if (header.includes(';base64')) {
      decoded = atob(payload.replace(/\s+/g, ''))
    } else {
      decoded = decodeURIComponent(payload)
    }
  } catch {
    return false
  }

  return !UNSAFE_SVG_PATTERN.test(decoded)
}

/**
 * Validate and normalize site logo URLs.
 * Allows http(s):// URLs, single-slash relative paths, and safe data:image/ URLs
 * (including sanitized data:image/svg+xml). Rejects javascript: and unsafe markup.
 */
export function sanitizeSiteLogo(
  value: string | null | undefined,
  fallback: string = DEFAULT_SITE_LOGO
): string {
  if (typeof value !== 'string') return fallback
  const trimmed = value.trim()
  if (!trimmed) return fallback

  // Reject raw markup / control characters / angle brackets outside data URLs
  if (/[\u0000-\u001f\u007f]/.test(trimmed)) return fallback
  if (/^\s*</.test(trimmed)) return fallback

  if (/^data:image\//i.test(trimmed)) {
    if (/^data:image\/svg\+xml/i.test(trimmed)) {
      return isSafeSvgDataUrl(trimmed) ? trimmed : fallback
    }
    return /[<>]/.test(trimmed) ? fallback : trimmed
  }

  const sanitized = sanitizeUrl(trimmed, {
    allowRelative: true,
    allowDataUrl: false,
  })
  return sanitized || fallback
}
