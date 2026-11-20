import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }),
}))

vi.mock('@/api/admin/groups', () => ({
  default: {
    listRPMOverrides: vi.fn().mockResolvedValue({ items: [], total: 0 }),
    listRateMultipliers: vi.fn().mockResolvedValue({ items: [], total: 0 }),
  },
}))

// platformColors 由平台清单 worker 改为读清单；这里只验证弹窗把 platformLabel
// 的结果作为 i18n fallback 传入（无 i18n 键的平台也能显示名称）。
vi.mock('@/utils/platformColors', async importOriginal => ({
  ...await importOriginal<typeof import('@/utils/platformColors')>(),
  platformLabel: (p: string) => `catalog-label-${p}`,
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, fallback?: string) => fallback ?? key }),
  }
})

import GroupRPMOverridesModal from '../GroupRPMOverridesModal.vue'
import GroupRateMultipliersModal from '../GroupRateMultipliersModal.vue'
import type { AdminGroup } from '@/types'

function makeGroup(platform: string): AdminGroup {
  return {
    id: 1,
    name: 'Test Group',
    platform: platform as AdminGroup['platform'],
    rpm_limit: 0,
    rate_multiplier: 1,
  } as unknown as AdminGroup
}

describe('Group platform modals label fallback', () => {
  it.each([
    ['GroupRPMOverridesModal', GroupRPMOverridesModal],
    ['GroupRateMultipliersModal', GroupRateMultipliersModal],
  ])('%s renders platformLabel fallback for platforms without i18n keys', (_name, Component) => {
    const w = mount(Component, {
      props: { show: true, group: makeGroup('testprov') },
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          PlatformIcon: true,
          Pagination: true,
          Icon: true,
        },
      },
    })
    expect(w.html()).toContain('catalog-label-testprov')
  })
})
