import { describe, expect, it } from 'vitest'
import en from '../locales/en'
import zh from '../locales/zh'
import de from '../locales/de'
import fr from '../locales/fr'
import ru from '../locales/ru'

function getNested(obj: Record<string, unknown>, dotKey: string): unknown {
  return dotKey.split('.').reduce<unknown>((cur, seg) => {
    if (cur && typeof cur === 'object' && seg in (cur as Record<string, unknown>)) {
      return (cur as Record<string, unknown>)[seg]
    }
    return undefined
  }, obj)
}

const USER_LOCALES = { en, zh, de, fr, ru } as const

const REQUIRED_V10_USER_KEYS = [
  'common.retry',
  'keys.lastUsedIp',
  'redeem.userRefreshFailed',
  'payment.allDisabled',
  'payment.rechargeRatePreview',
]

const REQUIRED_V10_ADMIN_KEYS = [
  'admin.usage.longContext',
  'admin.usage.longContextPricingTooltip',
  'admin.users.concurrencyNonNegative',
  'admin.subscriptions.status.suspended',
  'admin.subscriptions.expiringToday',
  'admin.subscriptions.expiringTomorrow',
  'admin.redeem.validityDaysRange',
]

describe('V10-T23 i18n key gate', () => {
  it('defines required V10 user-facing keys in all 5 locales', () => {
    const missing: string[] = []
    for (const [localeName, messages] of Object.entries(USER_LOCALES)) {
      for (const key of REQUIRED_V10_USER_KEYS) {
        const val = getNested(messages as unknown as Record<string, unknown>, key)
        if (typeof val !== 'string' || val.trim().length === 0) {
          missing.push(`${localeName}:${key}`)
        }
      }
    }
    expect(missing).toEqual([])
  })

  it('defines required V10 admin keys in en and zh', () => {
    const missing: string[] = []
    for (const [localeName, messages] of [
      ['en', en],
      ['zh', zh],
    ] as const) {
      for (const key of REQUIRED_V10_ADMIN_KEYS) {
        const val = getNested(messages as unknown as Record<string, unknown>, key)
        if (typeof val !== 'string' || val.trim().length === 0) {
          missing.push(`${localeName}:${key}`)
        }
      }
    }
    expect(missing).toEqual([])
  })
})
