import { describe, expect, it } from 'vitest'
import {
  PROXY_EXPIRY_DAY_MS,
  localDateTimeToRFC3339,
  proxyExpiryBadge,
  rfc3339ToLocalDateTime
} from '../proxyExpiry'

const NOW = Date.parse('2027-03-10T12:00:00Z')
const at = (ms: number) => new Date(NOW + ms).toISOString()

describe('proxyExpiryBadge', () => {
  it('shows no badge when the proxy has no expiry', () => {
    expect(proxyExpiryBadge(null, NOW)).toEqual({ tier: 'none' })
    expect(proxyExpiryBadge(undefined, NOW)).toEqual({ tier: 'none' })
    expect(proxyExpiryBadge('', NOW)).toEqual({ tier: 'none' })
  })

  it('treats an unparseable expiry as no expiry', () => {
    expect(proxyExpiryBadge('not-a-date', NOW)).toEqual({ tier: 'none' })
  })

  it('marks an expiry at exactly now as expired with zero overdue days', () => {
    expect(proxyExpiryBadge(at(0), NOW)).toEqual({ tier: 'expired', overdueDays: 0 })
  })

  it('counts whole days overdue for a proxy that expired at least a day ago', () => {
    expect(proxyExpiryBadge(at(-PROXY_EXPIRY_DAY_MS), NOW)).toEqual({ tier: 'expired', overdueDays: 1 })
    expect(proxyExpiryBadge(at(-3 * PROXY_EXPIRY_DAY_MS - 5000), NOW)).toEqual({
      tier: 'expired',
      overdueDays: 3
    })
  })

  it('keeps a proxy expired less than one day ago at zero overdue days', () => {
    expect(proxyExpiryBadge(at(-1), NOW)).toEqual({ tier: 'expired', overdueDays: 0 })
  })

  it('places an expiry 1ms in the future in the under-one-day tier, not expired', () => {
    expect(proxyExpiryBadge(at(1), NOW)).toEqual({ tier: 'under_day' })
  })

  it('places an expiry just under one day ahead in the under-one-day tier', () => {
    expect(proxyExpiryBadge(at(PROXY_EXPIRY_DAY_MS - 1), NOW)).toEqual({ tier: 'under_day' })
  })

  it('shows whole days remaining from one day ahead', () => {
    expect(proxyExpiryBadge(at(PROXY_EXPIRY_DAY_MS), NOW)).toEqual({ tier: 'days', days: 1 })
    expect(proxyExpiryBadge(at(7 * PROXY_EXPIRY_DAY_MS + 60_000), NOW)).toEqual({ tier: 'days', days: 7 })
  })
})

describe('localDateTimeToRFC3339', () => {
  it('returns null for an empty input', () => {
    expect(localDateTimeToRFC3339('')).toBeNull()
  })

  it('returns an RFC3339 UTC string for a datetime-local value', () => {
    const iso = localDateTimeToRFC3339('2027-03-10T12:30')
    expect(iso).not.toBeNull()
    expect(iso).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:00\.000Z$/)
    expect(Date.parse(iso as string)).toBe(new Date('2027-03-10T12:30').getTime())
  })
})

describe('rfc3339ToLocalDateTime', () => {
  it('returns an empty string when there is no expiry', () => {
    expect(rfc3339ToLocalDateTime(null)).toBe('')
    expect(rfc3339ToLocalDateTime(undefined)).toBe('')
  })

  it('round-trips through localDateTimeToRFC3339 at minute precision', () => {
    const input = '2027-03-10T12:30'
    expect(rfc3339ToLocalDateTime(localDateTimeToRFC3339(input))).toBe(input)
  })
})
