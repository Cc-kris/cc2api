import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  ALIPAY_DEEP_LINK_FALLBACK_MS,
  buildAlipayDeepLink,
  openAlipayDeepLinkWithFallback,
} from '../alipayDeepLink'

describe('alipayDeepLink', () => {
  beforeEach(() => {
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('wraps QR URLs in alipays scheme and preserves existing deep links', () => {
    expect(buildAlipayDeepLink('https://qr.alipay.com/bax123')).toBe(
      `alipays://platformapi/startapp?saId=10000007&qrcode=${encodeURIComponent('https://qr.alipay.com/bax123')}`,
    )
    expect(buildAlipayDeepLink('alipays://platformapi/startapp?saId=10000007&qrcode=abc')).toBe(
      'alipays://platformapi/startapp?saId=10000007&qrcode=abc',
    )
    expect(buildAlipayDeepLink('')).toBe('')
  })

  it('falls back to QR code after 2.5 seconds if the page stays visible', () => {
    const launch = vi.fn()
    const onFallback = vi.fn()

    openAlipayDeepLinkWithFallback('https://qr.alipay.com/bax123', onFallback, { launch })

    expect(launch).toHaveBeenCalledTimes(1)
    expect(onFallback).not.toHaveBeenCalled()

    vi.advanceTimersByTime(ALIPAY_DEEP_LINK_FALLBACK_MS - 1)
    expect(onFallback).not.toHaveBeenCalled()

    vi.advanceTimersByTime(1)
    expect(onFallback).toHaveBeenCalledTimes(1)
  })

  it('cancels the fallback timer when pagehide fires', () => {
    const launch = vi.fn()
    const onFallback = vi.fn()

    openAlipayDeepLinkWithFallback('https://qr.alipay.com/bax123', onFallback, { launch })

    window.dispatchEvent(new Event('pagehide'))
    vi.advanceTimersByTime(ALIPAY_DEEP_LINK_FALLBACK_MS + 500)

    expect(onFallback).not.toHaveBeenCalled()
  })

  it('cancels the fallback timer when visibilitychange becomes hidden', () => {
    const launch = vi.fn()
    const onFallback = vi.fn()
    const originalDescriptor = Object.getOwnPropertyDescriptor(document, 'visibilityState')
    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })

    openAlipayDeepLinkWithFallback('https://qr.alipay.com/bax123', onFallback, { launch })

    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
    document.dispatchEvent(new Event('visibilitychange'))
    vi.advanceTimersByTime(ALIPAY_DEEP_LINK_FALLBACK_MS + 500)

    expect(onFallback).not.toHaveBeenCalled()

    if (originalDescriptor) {
      Object.defineProperty(document, 'visibilityState', originalDescriptor)
    }
  })

  it('cancels timer and listeners when cleanup function is called', () => {
    const launch = vi.fn()
    const onFallback = vi.fn()

    const cleanup = openAlipayDeepLinkWithFallback('https://qr.alipay.com/bax123', onFallback, { launch })
    cleanup()
    vi.advanceTimersByTime(ALIPAY_DEEP_LINK_FALLBACK_MS + 500)

    expect(onFallback).not.toHaveBeenCalled()
  })
})
