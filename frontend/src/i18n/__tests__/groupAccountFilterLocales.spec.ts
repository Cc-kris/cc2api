import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

import en from '../locales/en'
import zh from '../locales/zh'

const ACCOUNT_FILTER_KEYS = [
  'title',
  'requireOauthOnly',
  'requireOauthOnlyEnabled',
  'requirePrivacySet',
  'requirePrivacySetEnabled',
  'disabled'
] as const

describe('group account filter locale labels', () => {
  it.each([
    ['English', en],
    ['Chinese', zh]
  ])('provides the account filter labels in %s', (_locale, messages) => {
    const filter = messages.admin.groups.accountFilter

    for (const key of ACCOUNT_FILTER_KEYS) {
      expect(filter[key]).toEqual(expect.any(String))
      expect(filter[key].trim().length).toBeGreaterThan(0)
    }
  })

  it('renders the create and edit account filter through i18n keys', () => {
    const source = readFileSync(
      resolve(process.cwd(), 'src/views/admin/GroupsView.vue'),
      'utf8'
    )

    for (const key of ACCOUNT_FILTER_KEYS) {
      expect(source).toContain(`t("admin.groups.accountFilter.${key}")`)
    }
    expect(source).not.toContain('>账号过滤控制<')
    expect(source).not.toContain('>仅允许 OAuth 账号</label')
    expect(source).not.toContain('>仅允许隐私保护已设置的账号</label')
    expect(source).not.toContain('"已启用 — 排除 API Key 类型账号"')
    expect(source).not.toContain('"已启用 — Privacy 未设置的账号将被排除"')
  })
})
