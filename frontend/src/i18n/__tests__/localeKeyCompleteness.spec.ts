import { describe, expect, it } from 'vitest'

import baseline from '../../../scripts/i18n-baseline.json'
import en from '../locales/en'
import zh from '../locales/zh'

type LocaleValue = Record<string, unknown>

function flattenLeafKeys(value: unknown, prefix = ''): string[] {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) {
    return prefix ? [prefix] : []
  }

  return Object.entries(value as LocaleValue).flatMap(([key, child]) => {
    const path = prefix ? `${prefix}.${key}` : key
    return flattenLeafKeys(child, path)
  })
}

function getAtPath(obj: LocaleValue, key: string): unknown {
  let current: unknown = obj
  for (const segment of key.split('.')) {
    if (current === null || typeof current !== 'object') return undefined
    current = (current as LocaleValue)[segment]
  }
  return current
}

describe('locale key completeness', () => {
  const enKeys = new Set(flattenLeafKeys(en))
  const zhKeys = new Set(flattenLeafKeys(zh))
  const allowedMissingInZh = new Set(baseline.missingInZh)
  const allowedMissingInEn = new Set(baseline.missingInEn)
  const allowedEmptyValues = new Set(baseline.emptyValues)

  it('introduces no new missing English/Chinese locale keys beyond baseline', () => {
    const missingInZh = [...enKeys].filter((k) => !zhKeys.has(k) && !allowedMissingInZh.has(k)).sort()
    const missingInEn = [...zhKeys].filter((k) => !enKeys.has(k) && !allowedMissingInEn.has(k)).sort()
    expect(missingInZh).toEqual([])
    expect(missingInEn).toEqual([])
  })

  it('introduces no new empty or non-string leaf values beyond baseline', () => {
    const empty: string[] = []
    for (const [locale, messages] of Object.entries({ en, zh })) {
      for (const key of flattenLeafKeys(messages)) {
        const value = getAtPath(messages as LocaleValue, key)
        if ((typeof value !== 'string' || value.trim() === '') && !allowedEmptyValues.has(`${locale}:${key}`)) {
          empty.push(`${locale}:${key}`)
        }
      }
    }
    expect(empty).toEqual([])
  })

  it('includes all V10-T36 and V10-T40 keys in both en and zh locales', () => {
    const requiredKeys = [
      'common.retry',
      'common.toggleMenu',
      'common.userMenu',
      'errors.pageNotFound',
      'usage.resetNow',
      'admin.accounts.expiresAtTimezoneHint',
      'admin.redeem.expiryDateRequired',
      'admin.redeem.localTimeZoneHint',
      'admin.dashboard.newUsersToday',
      'admin.dashboard.active',
      'admin.dashboard.ok',
      'admin.dashboard.err',
      'admin.dashboard.create',
      'admin.dashboard.userUsageTrend',
      'admin.groups.accountsUnit',
      'admin.groups.claudeMaxSimulation.title',
      'admin.groups.claudeMaxSimulation.hint',
      'payment.admin.allowUserRefund'
    ]
    for (const key of requiredKeys) {
      expect(typeof getAtPath(en as LocaleValue, key), `en:${key}`).toBe('string')
      expect(String(getAtPath(en as LocaleValue, key)).trim(), `en:${key}`).not.toBe('')
      expect(typeof getAtPath(zh as LocaleValue, key), `zh:${key}`).toBe('string')
      expect(String(getAtPath(zh as LocaleValue, key)).trim(), `zh:${key}`).not.toBe('')
    }
  })

  it('uses 费用 instead of 成本 for user-facing usage cost labels while preserving accountCost', () => {
    expect(getAtPath(zh as LocaleValue, 'usage.costDetails')).toBe('费用明细')
    expect(getAtPath(zh as LocaleValue, 'admin.usage.inputCost')).toBe('输入费用')
    expect(getAtPath(zh as LocaleValue, 'admin.usage.imageInputCost')).toBe('图片输入费用')
    expect(getAtPath(zh as LocaleValue, 'admin.usage.outputCost')).toBe('输出费用')
    expect(getAtPath(zh as LocaleValue, 'admin.usage.cacheCreationCost')).toBe('缓存创建费用')
    expect(getAtPath(zh as LocaleValue, 'admin.usage.cacheReadCost')).toBe('缓存读取费用')
    expect(getAtPath(zh as LocaleValue, 'usage.accountCost')).toBe('成本')
    expect(getAtPath(zh as LocaleValue, 'admin.dashboard.accountCost')).toBe('成本')
  })
})
