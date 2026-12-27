/**
 * Mobile Alipay precreate deep link helper with timed QR fallback (V10-R18).
 *
 * When a user pays via official Alipay on mobile with `alipay_mobile_precreate_deep_link`
 * enabled, we attempt to launch the Alipay app via `alipays://` deep link. If the page
 * does not move to background (`pagehide` / `visibilitychange` -> `hidden`) within
 * 2.5 seconds, we invoke `onFallback` so the UI falls back to displaying the QR code.
 */

export const ALIPAY_DEEP_LINK_FALLBACK_MS = 2500

export interface AlipayDeepLinkOptions {
  delayMs?: number
  win?: Pick<Window, 'location' | 'addEventListener' | 'removeEventListener' | 'setTimeout' | 'clearTimeout'>
  doc?: Pick<Document, 'visibilityState' | 'addEventListener' | 'removeEventListener'>
  /** Custom launcher override (useful for tests or iframe-free navigation) */
  launch?: (deepLink: string) => void
}

export function buildAlipayDeepLink(qrCode: string): string {
  const trimmed = String(qrCode || '').trim()
  if (!trimmed) return ''
  const lower = trimmed.toLowerCase()
  if (lower.startsWith('alipays://') || lower.startsWith('alipay://')) {
    return trimmed
  }
  return `alipays://platformapi/startapp?saId=10000007&qrcode=${encodeURIComponent(trimmed)}`
}

export function openAlipayDeepLinkWithFallback(
  qrCode: string,
  onFallback: () => void,
  options: AlipayDeepLinkOptions = {},
): () => void {
  const deepLink = buildAlipayDeepLink(qrCode)
  const delayMs = options.delayMs ?? ALIPAY_DEEP_LINK_FALLBACK_MS
  const win = options.win ?? (typeof window !== 'undefined' ? window : undefined)
  const doc = options.doc ?? (typeof document !== 'undefined' ? document : undefined)

  if (!deepLink) {
    onFallback()
    return () => {}
  }

  let settled = false
  let timer: ReturnType<typeof setTimeout> | number | null = null

  const cleanup = () => {
    if (timer !== null) {
      if (win?.clearTimeout) {
        win.clearTimeout(timer as number)
      } else {
        clearTimeout(timer)
      }
      timer = null
    }
    win?.removeEventListener('pagehide', handleBackground)
    doc?.removeEventListener('visibilitychange', handleVisibilityChange)
  }

  const handleBackground = () => {
    if (settled) return
    settled = true
    cleanup()
  }

  const handleVisibilityChange = () => {
    if (doc?.visibilityState === 'hidden') {
      handleBackground()
    }
  }

  win?.addEventListener('pagehide', handleBackground)
  doc?.addEventListener('visibilitychange', handleVisibilityChange)

  const setTimer = win?.setTimeout ? win.setTimeout.bind(win) : setTimeout
  timer = setTimer(() => {
    if (settled) return
    settled = true
    cleanup()
    onFallback()
  }, delayMs)

  try {
    if (options.launch) {
      options.launch(deepLink)
    } else if (win?.location) {
      win.location.href = deepLink
    }
  } catch {
    if (!settled) {
      settled = true
      cleanup()
      onFallback()
    }
  }

  return () => {
    if (!settled) {
      settled = true
    }
    cleanup()
  }
}
