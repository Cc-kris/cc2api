import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { defineComponent } from 'vue'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import {
  encodeAdminAccessPermissionKey,
  useAdminAccessKeyPermissions,
} from '../useAdminAccessKeyPermissions'
import type { AdminAccessPermission } from '@/api/admin/settings'

function mountWithLocale(locale: 'zh' | 'en') {
  const i18n = createI18n({
    legacy: false,
    locale,
    fallbackLocale: 'en',
    messages: { zh, en },
  })
  let result!: ReturnType<typeof useAdminAccessKeyPermissions>
  const Harness = defineComponent({
    setup() {
      result = useAdminAccessKeyPermissions()
      return () => null
    },
  })
  const wrapper = mount(Harness, { global: { plugins: [i18n] } })
  return { result, wrapper, i18n }
}

describe('useAdminAccessKeyPermissions', () => {
  it('encodes underscores and dots using ES2020-compatible global regex without replaceAll', () => {
    const source = readFileSync(
      resolve(process.cwd(), 'src/composables/useAdminAccessKeyPermissions.ts'),
      'utf8',
    )
    expect(source).not.toContain('replaceAll')
    expect(encodeAdminAccessPermissionKey('accounts.read')).toBe('accounts_dread')
    expect(encodeAdminAccessPermissionKey('upstream_finance_protocols.read')).toBe(
      'upstream_ufinance_uprotocols_dread',
    )
    expect(encodeAdminAccessPermissionKey('ops.ai_analysis.write')).toBe(
      'ops_dai_uanalysis_dwrite',
    )
    expect(encodeAdminAccessPermissionKey('audit_logs.read')).toBe('audit_ulogs_dread')
  })

  it('resolves known permission labels and categories in zh and en', () => {
    const perm: AdminAccessPermission = {
      id: 'upstream_finance_protocols.read',
      label: '读取上游财务协议和版本',
      category: '上游财务',
      scope: 'global',
    }
    const zhCtx = mountWithLocale('zh')
    expect(zhCtx.result.permissionLabel(perm)).toBe('读取上游财务协议和版本')
    expect(zhCtx.result.permissionCategory(perm)).toBe('上游财务')
    zhCtx.wrapper.unmount()

    const enCtx = mountWithLocale('en')
    expect(enCtx.result.permissionLabel(perm)).toBe(
      'Read upstream finance protocols and versions',
    )
    expect(enCtx.result.permissionCategory(perm)).toBe('Upstream Finance')
    enCtx.wrapper.unmount()
  })

  it('falls back to unknownPermission and other without leaking backend Chinese text', () => {
    const unknown: AdminAccessPermission = {
      id: 'future_module.special_action',
      label: '后端中文标签不可泄露',
      category: '后端中文分类不可泄露',
      scope: 'global',
    }

    const enCtx = mountWithLocale('en')
    expect(enCtx.result.permissionLabel(unknown)).toBe(
      'Unknown permission (future_module.special_action)',
    )
    expect(enCtx.result.permissionCategory(unknown)).toBe('Other')
    enCtx.wrapper.unmount()

    const zhCtx = mountWithLocale('zh')
    expect(zhCtx.result.permissionLabel(unknown)).toBe(
      '未知权限（future_module.special_action）',
    )
    expect(zhCtx.result.permissionCategory(unknown)).toBe('其他')
    zhCtx.wrapper.unmount()
  })
})
