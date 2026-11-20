import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import AccountTableFilters from '@/components/admin/account/AccountTableFilters.vue'
import GroupRPMOverridesModal from '@/components/admin/group/GroupRPMOverridesModal.vue'
import GroupRateMultipliersModal from '@/components/admin/group/GroupRateMultipliersModal.vue'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import Select from '@/components/common/Select.vue'
import {
  BUILTIN_PLATFORM_CATALOG,
  resetPlatformCatalog,
  setPlatformCatalog,
  type PlatformSpec,
} from '@/constants/platformCatalog'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { AdminGroup } from '@/types'
import GroupsView from '../GroupsView.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: vi.fn().mockResolvedValue({ items: [], total: 0, pages: 0 }),
      getUsageSummary: vi.fn().mockResolvedValue([]),
      getCapacitySummary: vi.fn().mockResolvedValue([]),
      getGroupRPMOverrides: vi.fn().mockResolvedValue([]),
      getGroupRateMultipliers: vi.fn().mockResolvedValue([]),
    },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))

enableAutoUnmount(afterEach)
afterEach(() => {
  resetPlatformCatalog()
  vi.clearAllMocks()
})

const provider: PlatformSpec = {
  id: 'ac09_fixture', display_name: 'Catalog Fixture', gateway: 'openai', cn_provider: false,
  group_platform: true, quota_platform: true,
}
const registerProvider = () => setPlatformCatalog({
  platforms: [...BUILTIN_PLATFORM_CATALOG.platforms, provider],
})
const dialogStub = { props: ['show'], template: '<div v-if="show"><slot /></div>' }

describe.each(['en', 'zh'] as const)('AC09 admin platform catalog (%s)', locale => {
  const makeI18n = () => createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false })

  it('renders and applies new account and group filter options, respecting group eligibility', async () => {
    const filters = { platform: '', type: 'apikey', status: 'active', group: '7' }
    const accounts = mount(AccountTableFilters, {
      props: { searchQuery: '', filters },
      global: { plugins: [makeI18n()], stubs: { Teleport: true } },
    })
    const i18n = makeI18n()
    const groups = mount(GroupsView, {
      global: {
        plugins: [i18n],
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: { template: '<div><slot name="filters" /></div>' },
          BaseDialog: dialogStub, Teleport: true, ConfirmDialog: true,
        },
      },
    })
    const accountMenu = accounts.findAllComponents(Select)[0]
    const groupMenu = groups.findAllComponents(Select).find(select =>
      select.props('placeholder') === i18n.global.t('admin.groups.allPlatforms'))!
    const options = (menu: typeof accountMenu) => menu.findAll('[role="option"]')

    await accountMenu.get('button').trigger('click')
    expect(options(accountMenu).map(option => option.text())).not.toContain(provider.display_name)
    registerProvider()
    await nextTick()
    expect(options(accountMenu).map(option => option.text())).toEqual(
      expect.arrayContaining(['Ollama', 'Seedace', provider.display_name]),
    )
    await options(accountMenu).find(option => option.text() === provider.display_name)!.trigger('click')
    expect(accounts.emitted('update:filters')).toEqual([[{ ...filters, platform: provider.id }]])
    expect(accounts.emitted('change')).toHaveLength(1)

    await groupMenu.get('button').trigger('click')
    const groupLabels = options(groupMenu).map(option => option.text())
    expect(groupLabels).toEqual(expect.arrayContaining(['Seedace', provider.display_name]))
    expect(groupLabels).not.toContain('Ollama')
    await options(groupMenu).find(option => option.text() === provider.display_name)!.trigger('click')
    await flushPromises()
    expect(adminAPI.groups.list).toHaveBeenLastCalledWith(
      expect.any(Number), expect.any(Number), expect.objectContaining({ platform: provider.id }),
      expect.objectContaining({ signal: expect.any(AbortSignal) }),
    )
  })

  it.each([
    ['RPM', GroupRPMOverridesModal],
    ['rate', GroupRateMultipliersModal],
  ] as const)('uses the catalog name and neutral colors in the %s dialog', async (_kind, Dialog) => {
    registerProvider()
    const i18n = makeI18n()
    expect(i18n.global.te(`admin.groups.platforms.${provider.id}`)).toBe(false)
    const group = { id: 7, name: 'AC09 group', platform: provider.id, rate_multiplier: 1, rpm_limit: 0 } as AdminGroup
    const wrapper = mount(Dialog, {
      props: { show: false, group },
      global: { plugins: [i18n], stubs: { BaseDialog: dialogStub } },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    const icon = wrapper.getComponent(PlatformIcon)
    expect(icon.props('platform')).toBe(provider.id)
    const badge = () => wrapper.getComponent(PlatformIcon).get('svg').element.parentElement!
    expect(badge().textContent?.trim()).toBe(provider.display_name)
    expect([...badge().classList]).toEqual(expect.arrayContaining(['text-neutral-600', 'dark:text-neutral-400']))

    await wrapper.setProps({ group: { ...group, platform: 'gemini' } })
    expect([...badge().classList]).toEqual(expect.arrayContaining(['text-blue-700', 'dark:text-blue-400']))
  })
})
