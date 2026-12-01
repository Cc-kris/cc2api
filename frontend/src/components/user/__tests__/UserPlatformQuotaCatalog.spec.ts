import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { PlatformQuotaItem } from '@/api/admin/users'
import UserPlatformQuotaModal from '@/components/admin/user/UserPlatformQuotaModal.vue'
import { BUILTIN_PLATFORM_CATALOG, resetPlatformCatalog, setPlatformCatalog } from '@/constants/platformCatalog'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { AdminUser } from '@/types'
import UserPlatformQuotaCell from '../UserPlatformQuotaCell.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: { users: { getPlatformQuotas: vi.fn(), updatePlatformQuotas: vi.fn() } },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))

enableAutoUnmount(afterEach)
afterEach(() => {
  resetPlatformCatalog()
  vi.resetAllMocks()
})

const platform = 'ac09_user_quota_fixture'
const name = 'Catalog User Quota Fixture'
const historical = 'unregistered-quota-platform'
const quota = (platform: string, daily_limit_usd: number): PlatformQuotaItem => ({
  platform, daily_limit_usd, weekly_limit_usd: null, monthly_limit_usd: null,
  daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0,
})
const quotas = [quota(historical, 7), quota('anthropic', 5), quota(platform, 0)]
const dialogStub = { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' }

function registerFixture() {
  setPlatformCatalog({ platforms: [
    { id: platform, display_name: name, gateway: 'none', cn_provider: false, group_platform: true, quota_platform: true },
    ...BUILTIN_PLATFORM_CATALOG.platforms,
  ] })
}

describe.each(['en', 'zh'] as const)('AC09 user quota labels (%s)', locale => {
  const makeI18n = () => createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false })

  it('shows the registered display name first and leaves the unknown historical ID last', () => {
    registerFixture()
    const i18n = makeI18n()
    expect(i18n.global.te(`admin.groups.platforms.${platform}`)).toBe(false)
    const cell = mount(UserPlatformQuotaCell, { props: { quotas }, global: { plugins: [i18n] } })
    const rowLabels = Array.from(cell.element.children, row => row.firstElementChild?.textContent?.trim())
    expect(rowLabels).toHaveLength(3)
    expect(rowLabels.at(-1)).toBe(historical)
    expect(rowLabels[0]).toContain(name)
  })

  it('labels the editable catalog row without submitting a display name or historical ID', async () => {
    registerFixture()
    const i18n = makeI18n()
    vi.mocked(adminAPI.users.getPlatformQuotas).mockResolvedValue({ platform_quotas: quotas })
    vi.mocked(adminAPI.users.updatePlatformQuotas).mockResolvedValue({ platform_quotas: [] })
    const modal = mount(UserPlatformQuotaModal, {
      props: { show: false, user: { id: 99, email: 'quota@example.invalid' } as AdminUser },
      global: { plugins: [i18n], stubs: { BaseDialog: dialogStub } },
    })
    await modal.setProps({ show: true })
    await flushPromises()
    const rows = modal.findAll('tbody tr')
    expect(rows.map(row => row.get('td').text())).not.toContain(historical)
    expect.soft(rows[0].get('td').text()).toContain(name)
    const inputs = rows[0].findAll<HTMLInputElement>('input[type="number"]')
    expect(inputs.map(input => input.element.value)).toEqual(['0', '', ''])
    await inputs[1].setValue('7.5')
    const save = modal.findAll('button').find(button => button.text() === i18n.global.t('admin.users.platformQuota.save'))!
    await save.trigger('click')
    await flushPromises()
    const [[userId, payload]] = vi.mocked(adminAPI.users.updatePlatformQuotas).mock.calls
    expect(userId).toBe(99)
    expect(payload[0]).toEqual({ platform, daily_limit_usd: 0, weekly_limit_usd: 7.5, monthly_limit_usd: null })
    expect(payload.map(row => row.platform)).not.toContain(historical)
  })
})
