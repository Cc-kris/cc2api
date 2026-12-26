import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import {
  IP_GEO_CACHE_KEY,
  IP_GEO_CACHE_TTL_MS,
  batchLookupIpGeo,
  clearIpGeoCache,
  getCachedIpGeo,
  isPrivateIp,
  lookupIpGeo,
} from '../ipGeoLookup'

describe('ipGeoLookup', () => {
  const fetchMock = vi.fn()

  beforeEach(() => {
    vi.stubGlobal('fetch', fetchMock)
    fetchMock.mockReset()
    clearIpGeoCache()
  })

  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('identifies private and loopback IPv4/IPv6 addresses', () => {
    expect(isPrivateIp('127.0.0.1')).toBe(true)
    expect(isPrivateIp('10.0.1.5')).toBe(true)
    expect(isPrivateIp('172.16.0.1')).toBe(true)
    expect(isPrivateIp('172.31.255.254')).toBe(true)
    expect(isPrivateIp('192.168.1.10')).toBe(true)
    expect(isPrivateIp('169.254.1.1')).toBe(true)
    expect(isPrivateIp('100.64.0.1')).toBe(true)
    expect(isPrivateIp('::1')).toBe(true)
    expect(isPrivateIp('fe80::1')).toBe(true)
    expect(isPrivateIp('fc00::1')).toBe(true)
    expect(isPrivateIp('fd12:3456::1')).toBe(true)
    expect(isPrivateIp('::ffff:192.168.1.1')).toBe(true)

    expect(isPrivateIp('8.8.8.8')).toBe(false)
    expect(isPrivateIp('172.32.0.1')).toBe(false)
    expect(isPrivateIp('2001:4860:4860::8888')).toBe(false)
    expect(isPrivateIp('::ffff:8.8.8.8')).toBe(false)
  })

  it('skips external fetch for private IPs', async () => {
    const res = await lookupIpGeo('192.168.1.1')
    expect(res.status).toBe('private')
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('caches successful lookups for 24 hours and expires afterwards', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T00:00:00Z'))

    fetchMock.mockResolvedValueOnce({
      ok: true,
      json: async () => ({
        ip: '8.8.8.8',
        country: 'United States',
        region: 'California',
        city: 'Mountain View',
        organization_name: 'Google LLC',
      }),
    })

    const first = await lookupIpGeo('8.8.8.8')
    expect(first.status).toBe('success')
    expect(first.data?.label).toBe('United States · California · Mountain View')
    expect(fetchMock).toHaveBeenCalledTimes(1)

    const second = await lookupIpGeo('8.8.8.8')
    expect(second.status).toBe('success')
    expect(fetchMock).toHaveBeenCalledTimes(1)

    // Advance past 24h TTL
    vi.advanceTimersByTime(IP_GEO_CACHE_TTL_MS + 1000)
    expect(getCachedIpGeo('8.8.8.8')).toBeNull()
  })

  it('survives corrupted or throwing localStorage', async () => {
    const badStorage = {
      getItem: vi.fn(() => '{not-valid-json'),
      setItem: vi.fn(() => {
        throw new Error('QuotaExceeded')
      }),
      removeItem: vi.fn(() => {
        throw new Error('Disabled')
      }),
    }
    vi.stubGlobal('localStorage', badStorage)
    clearIpGeoCache()

    fetchMock.mockResolvedValueOnce({
      ok: true,
      json: async () => ({ ip: '1.1.1.1', country: 'Australia' }),
    })

    const res = await lookupIpGeo('1.1.1.1')
    expect(res.status).toBe('success')
    expect(res.data?.label).toBe('Australia')
    expect(IP_GEO_CACHE_KEY).toBe('usage-ip-geo-cache-v1')
  })

  it('deduplicates, skips private IPs, chunks at 50, and reports partial failures in batchLookupIpGeo', async () => {
    const publicIps = Array.from({ length: 51 }, (_, i) => `1.2.3.${i + 1}`)
    const allIps = ['10.0.0.1', '1.2.3.1', ...publicIps]

    fetchMock
      .mockResolvedValueOnce({
        ok: true,
        json: async () =>
          publicIps.slice(0, 50).map((ip) => ({ ip, country: 'CountryA' })),
      })
      .mockResolvedValueOnce({
        ok: false,
        status: 500,
      })

    const result = await batchLookupIpGeo(allIps, { chunkSize: 50, concurrency: 2 })
    expect(fetchMock).toHaveBeenCalledTimes(2)
    expect(result.skippedPrivate).toBe(1)
    expect(result.succeeded).toBe(50)
    expect(result.failed).toBe(1)
  })
})
