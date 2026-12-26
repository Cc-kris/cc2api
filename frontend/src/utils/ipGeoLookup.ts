import { ref } from 'vue'

export const IP_GEO_CACHE_KEY = 'usage-ip-geo-cache-v1'
export const IP_GEO_CACHE_TTL_MS = 24 * 60 * 60 * 1000
export const IP_GEO_BATCH_CHUNK_SIZE = 50
export const IP_GEO_DEFAULT_CONCURRENCY = 4

export type IpGeoStatus = 'idle' | 'loading' | 'success' | 'error' | 'private'

export interface IpGeoData {
  ip: string
  country?: string
  country_code?: string
  region?: string
  city?: string
  organization?: string
  label: string
}

export interface IpGeoCacheEntry {
  data: IpGeoData
  cachedAt: number
}

export interface IpGeoLookupResult {
  ip: string
  status: 'success' | 'error' | 'private'
  data?: IpGeoData
  error?: string
}

export interface IpGeoBatchResult {
  results: Record<string, IpGeoLookupResult>
  succeeded: number
  failed: number
  skippedPrivate: number
}

interface GeoJsResponse {
  ip?: string
  country?: string
  country_code?: string
  region?: string
  city?: string
  organization?: string
  organization_name?: string
}

const memoryCache = new Map<string, IpGeoCacheEntry>()
const inFlightRequests = new Map<string, Promise<IpGeoLookupResult>>()
let storageLoaded = false

/**
 * Reactive tick incremented whenever the cache changes so IpGeoCell instances
 * reflect results populated by IpGeoBatchToolbar or another cell.
 */
export const ipGeoCacheVersion = ref(0)

function notifyCacheChange() {
  ipGeoCacheVersion.value += 1
}

function normalizeIp(raw: string): string {
  return raw.trim().toLowerCase()
}

function parseIpv4(ip: string): number[] | null {
  const parts = ip.split('.')
  if (parts.length !== 4) return null
  const octets: number[] = []
  for (const part of parts) {
    if (!/^\d{1,3}$/.test(part)) return null
    const value = Number(part)
    if (!Number.isInteger(value) || value < 0 || value > 255) return null
    octets.push(value)
  }
  return octets
}

function isPrivateIpv4(octets: number[]): boolean {
  const [a, b] = octets
  if (a === 0) return true // 0.0.0.0/8
  if (a === 10) return true // 10.0.0.0/8
  if (a === 127) return true // 127.0.0.0/8
  if (a === 169 && b === 254) return true // 169.254.0.0/16 link-local
  if (a === 172 && b >= 16 && b <= 31) return true // 172.16.0.0/12
  if (a === 192 && b === 168) return true // 192.168.0.0/16
  if (a === 100 && b >= 64 && b <= 127) return true // 100.64.0.0/10 CGNAT
  if (a >= 224) return true // multicast / reserved
  return false
}

function expandIpv6(ip: string): number[] | null {
  let clean = ip
  const zoneIdx = clean.indexOf('%')
  if (zoneIdx >= 0) {
    clean = clean.slice(0, zoneIdx)
  }
  if (clean.includes('.')) {
    const lastColon = clean.lastIndexOf(':')
    if (lastColon < 0) return null
    const v4 = parseIpv4(clean.slice(lastColon + 1))
    if (!v4) return null
    const hi = ((v4[0] << 8) | v4[1]).toString(16)
    const lo = ((v4[2] << 8) | v4[3]).toString(16)
    clean = `${clean.slice(0, lastColon)}:${hi}:${lo}`
  }

  const sides = clean.split('::')
  if (sides.length > 2) return null

  const left = sides[0] ? sides[0].split(':') : []
  const right = sides.length === 2 && sides[1] ? sides[1].split(':') : []
  const missing = sides.length === 2 ? 8 - left.length - right.length : 0
  if (missing < 0 || (sides.length === 1 && left.length !== 8)) return null

  const full = [...left, ...Array<string>(missing).fill('0'), ...right]
  if (full.length !== 8) return null

  const groups: number[] = []
  for (const g of full) {
    if (!/^[0-9a-f]{1,4}$/i.test(g)) return null
    groups.push(parseInt(g, 16))
  }
  return groups
}

/**
 * Detects private, loopback, link-local, unspecified, ULA, multicast,
 * and IPv4-mapped private IPv6 addresses so no external geo request is sent.
 */
export function isPrivateIp(rawIp: string): boolean {
  const ip = normalizeIp(rawIp)
  if (!ip) return false

  const v4 = parseIpv4(ip)
  if (v4) return isPrivateIpv4(v4)

  if (!ip.includes(':')) return false
  const groups = expandIpv6(ip)
  if (!groups) return false

  const allZero = groups.every((g) => g === 0)
  if (allZero) return true // ::
  if (groups.slice(0, 7).every((g) => g === 0) && groups[7] === 1) return true // ::1

  const first = groups[0]
  if ((first & 0xfe00) === 0xfc00) return true // fc00::/7 ULA
  if ((first & 0xffc0) === 0xfe80) return true // fe80::/10 link-local
  if ((first & 0xff00) === 0xff00) return true // ff00::/8 multicast

  // IPv4-mapped IPv6 ::ffff:a.b.c.d
  if (groups.slice(0, 5).every((g) => g === 0) && groups[5] === 0xffff) {
    const v4Mapped = [
      (groups[6] >> 8) & 0xff,
      groups[6] & 0xff,
      (groups[7] >> 8) & 0xff,
      groups[7] & 0xff,
    ]
    return isPrivateIpv4(v4Mapped)
  }

  return false
}

export function getIpGeoDetailUrl(ip: string): string {
  return `https://www.geojs.io/ip/geo/${encodeURIComponent(ip.trim())}`
}

function formatGeoLabel(raw: GeoJsResponse): string {
  const parts = [raw.country, raw.region, raw.city]
    .map((v) => (typeof v === 'string' ? v.trim() : ''))
    .filter((v, idx, arr) => v.length > 0 && arr.indexOf(v) === idx)
  if (parts.length > 0) return parts.join(' · ')
  const org = (raw.organization_name || raw.organization || '').trim()
  return org
}

function loadStorageCache() {
  if (storageLoaded) return
  storageLoaded = true
  try {
    if (typeof localStorage === 'undefined') return
    const raw = localStorage.getItem(IP_GEO_CACHE_KEY)
    if (!raw) return
    const parsed = JSON.parse(raw) as Record<string, IpGeoCacheEntry>
    if (!parsed || typeof parsed !== 'object') return
    const now = Date.now()
    for (const [key, entry] of Object.entries(parsed)) {
      if (
        entry &&
        typeof entry === 'object' &&
        typeof entry.cachedAt === 'number' &&
        entry.data &&
        typeof entry.data === 'object' &&
        typeof entry.data.label === 'string' &&
        now - entry.cachedAt < IP_GEO_CACHE_TTL_MS
      ) {
        memoryCache.set(key, entry)
      }
    }
  } catch {
    // Corrupted or disabled localStorage must never break the page.
  }
}

function persistStorageCache() {
  try {
    if (typeof localStorage === 'undefined') return
    const now = Date.now()
    const payload: Record<string, IpGeoCacheEntry> = {}
    for (const [key, entry] of memoryCache.entries()) {
      if (now - entry.cachedAt < IP_GEO_CACHE_TTL_MS) {
        payload[key] = entry
      } else {
        memoryCache.delete(key)
      }
    }
    localStorage.setItem(IP_GEO_CACHE_KEY, JSON.stringify(payload))
  } catch {
    // Quota exceeded or disabled localStorage is silently ignored.
  }
}

export function getCachedIpGeo(rawIp: string): IpGeoData | null {
  const key = normalizeIp(rawIp)
  if (!key) return null
  loadStorageCache()
  const entry = memoryCache.get(key)
  if (!entry) return null
  if (Date.now() - entry.cachedAt >= IP_GEO_CACHE_TTL_MS) {
    memoryCache.delete(key)
    return null
  }
  return entry.data
}

function setCachedIpGeo(rawIp: string, data: IpGeoData) {
  const key = normalizeIp(rawIp)
  if (!key) return
  loadStorageCache()
  memoryCache.set(key, { data, cachedAt: Date.now() })
  persistStorageCache()
  notifyCacheChange()
}

export function clearIpGeoCache() {
  memoryCache.clear()
  inFlightRequests.clear()
  storageLoaded = true
  try {
    if (typeof localStorage !== 'undefined') {
      localStorage.removeItem(IP_GEO_CACHE_KEY)
    }
  } catch {
    // Ignore storage errors.
  }
  notifyCacheChange()
}

function toGeoData(ip: string, raw: GeoJsResponse): IpGeoData {
  return {
    ip: raw.ip || ip,
    country: raw.country?.trim() || undefined,
    country_code: raw.country_code?.trim() || undefined,
    region: raw.region?.trim() || undefined,
    city: raw.city?.trim() || undefined,
    organization: (raw.organization_name || raw.organization)?.trim() || undefined,
    label: formatGeoLabel(raw) || ip,
  }
}

export async function lookupIpGeo(
  rawIp: string,
  options: { force?: boolean; signal?: AbortSignal } = {},
): Promise<IpGeoLookupResult> {
  const ip = rawIp.trim()
  const key = normalizeIp(ip)
  if (!key) {
    return { ip: rawIp, status: 'error', error: 'empty_ip' }
  }

  if (isPrivateIp(key)) {
    return { ip, status: 'private' }
  }

  if (!options.force) {
    const cached = getCachedIpGeo(key)
    if (cached) {
      return { ip, status: 'success', data: cached }
    }
  }

  const existing = inFlightRequests.get(key)
  if (existing && !options.force) {
    return existing
  }

  let promise!: Promise<IpGeoLookupResult>
  promise = (async (): Promise<IpGeoLookupResult> => {
    try {
      const response = await fetch(
        `https://get.geojs.io/v1/ip/geo/${encodeURIComponent(ip)}.json`,
        { signal: options.signal },
      )
      if (!response.ok) {
        return { ip, status: 'error', error: `HTTP ${response.status}` }
      }
      const json = (await response.json()) as GeoJsResponse
      const data = toGeoData(ip, json)
      setCachedIpGeo(key, data)
      return { ip, status: 'success', data }
    } catch (error) {
      return {
        ip,
        status: 'error',
        error: error instanceof Error ? error.message : 'lookup_failed',
      }
    } finally {
      if (inFlightRequests.get(key) === promise) {
        inFlightRequests.delete(key)
      }
    }
  })()

  inFlightRequests.set(key, promise)
  return promise
}

async function fetchBatchChunk(chunk: string[], signal?: AbortSignal): Promise<Record<string, IpGeoLookupResult>> {
  const out: Record<string, IpGeoLookupResult> = {}
  const query = chunk.map((ip) => encodeURIComponent(ip)).join(',')
  try {
    const response = await fetch(`https://get.geojs.io/v1/ip/geo.json?ip=${query}`, { signal })
    if (!response.ok) {
      for (const ip of chunk) {
        out[normalizeIp(ip)] = { ip, status: 'error', error: `HTTP ${response.status}` }
      }
      return out
    }
    const payload = (await response.json()) as GeoJsResponse[] | GeoJsResponse
    const rows = Array.isArray(payload) ? payload : [payload]
    const byIp = new Map<string, GeoJsResponse>()
    for (const row of rows) {
      if (row?.ip) byIp.set(normalizeIp(row.ip), row)
    }
    for (const ip of chunk) {
      const key = normalizeIp(ip)
      const matched = byIp.get(key)
      if (matched) {
        const data = toGeoData(ip, matched)
        setCachedIpGeo(key, data)
        out[key] = { ip, status: 'success', data }
      } else {
        out[key] = { ip, status: 'error', error: 'missing_entry' }
      }
    }
  } catch (error) {
    const message = error instanceof Error ? error.message : 'lookup_failed'
    for (const ip of chunk) {
      out[normalizeIp(ip)] = { ip, status: 'error', error: message }
    }
  }
  return out
}

export async function batchLookupIpGeo(
  ips: string[],
  options: {
    force?: boolean
    chunkSize?: number
    concurrency?: number
    signal?: AbortSignal
  } = {},
): Promise<IpGeoBatchResult> {
  const chunkSize = Math.max(1, options.chunkSize ?? IP_GEO_BATCH_CHUNK_SIZE)
  const concurrency = Math.max(1, options.concurrency ?? IP_GEO_DEFAULT_CONCURRENCY)

  const results: Record<string, IpGeoLookupResult> = {}
  const toFetch: string[] = []
  const seen = new Set<string>()
  let skippedPrivate = 0
  let succeeded = 0
  let failed = 0

  for (const raw of ips) {
    const ip = raw?.trim()
    if (!ip) continue
    const key = normalizeIp(ip)
    if (seen.has(key)) continue
    seen.add(key)

    if (isPrivateIp(key)) {
      results[key] = { ip, status: 'private' }
      skippedPrivate += 1
      continue
    }

    if (!options.force) {
      const cached = getCachedIpGeo(key)
      if (cached) {
        results[key] = { ip, status: 'success', data: cached }
        succeeded += 1
        continue
      }
    }

    toFetch.push(ip)
  }

  const chunks: string[][] = []
  for (let i = 0; i < toFetch.length; i += chunkSize) {
    chunks.push(toFetch.slice(i, i + chunkSize))
  }

  let cursor = 0
  const workers = Array.from({ length: Math.min(concurrency, chunks.length) }, async () => {
    while (cursor < chunks.length) {
      const idx = cursor++
      const chunkResults = await fetchBatchChunk(chunks[idx], options.signal)
      for (const [key, res] of Object.entries(chunkResults)) {
        results[key] = res
        if (res.status === 'success') succeeded += 1
        else if (res.status === 'error') failed += 1
      }
    }
  })

  await Promise.all(workers)
  return { results, succeeded, failed, skippedPrivate }
}
