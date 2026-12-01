import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import PlatformTypeBadge from '@/components/common/PlatformTypeBadge.vue'
import { BUILTIN_PLATFORM_CATALOG, resetPlatformCatalog, setPlatformCatalog } from '@/constants/platformCatalog'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import GroupsView from '../GroupsView.vue'

const { platform, displayName } = vi.hoisted(() => ({
  platform: 'ac09_table_fixture', displayName: 'Catalog Table Fixture',
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: vi.fn().mockResolvedValue({ items: [{ id: 71, platform }], total: 1, pages: 1 }),
      getUsageSummary: vi.fn().mockResolvedValue([]),
      getCapacitySummary: vi.fn().mockResolvedValue([]),
    },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))

enableAutoUnmount(afterEach)
afterEach(resetPlatformCatalog)

function registerPlatform() {
  setPlatformCatalog({ platforms: [...BUILTIN_PLATFORM_CATALOG.platforms, {
    id: platform, display_name: displayName, gateway: 'openai', cn_provider: false,
    group_platform: true, quota_platform: true,
  }] })
}

function expectNeutralBadge(classes: string[]) {
  expect.soft(classes.some(name => /^(dark:)?bg-(neutral|gray|slate|zinc)-/.test(name))).toBe(true)
  expect.soft(classes.some(name => /^dark:text-(neutral|gray|slate|zinc)-/.test(name))).toBe(true)
  expect.soft(classes.some(name => /^(dark:)?(bg|text)-(blue|emerald|green)-/.test(name))).toBe(false)
}

describe.each(['en', 'zh'] as const)('AC09 table platform badges (%s)', locale => {
  const makeI18n = () => createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false })

  it('uses the catalog name and neutral palette in the group platform cell', async () => {
    registerPlatform()
    const wrapper = mount(GroupsView, {
      global: {
        plugins: [makeI18n()],
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: { template: '<div><slot name="table" /></div>' },
          DataTable: {
            props: ['data'],
            template: '<div v-if="data.length" data-testid="platform-cell"><slot name="cell-platform" :value="data[0].platform" :row="data[0]" /></div>',
          },
          BaseDialog: true,
          ConfirmDialog: true,
          GroupRateMultipliersModal: true,
          GroupRPMOverridesModal: true,
        },
      },
    })
    await flushPromises()
    const pill = wrapper.get('[data-testid="platform-cell"] > span')
    expect.soft(pill.text()).toBe(displayName)
    expectNeutralBadge(pill.classes())
  })

  it('uses the catalog name and neutral palette in the account table platform badge', () => {
    registerPlatform()
    const wrapper = mount(PlatformTypeBadge, {
      props: { platform, type: 'apikey' },
      global: { plugins: [makeI18n()] },
    })
    const platformPill = wrapper.get('div > span').element
    expect.soft(platformPill.textContent?.trim()).toBe(displayName)
    expectNeutralBadge([...platformPill.classList])
  })
})
