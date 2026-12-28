import { describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { COMPOSITE_ROUTE_TARGET_PLATFORMS } from '@/components/admin/group/compositeRouteValidation'
import { DEFAULT_GROK_MODEL, DEFAULT_MINIMAX_MODEL, DEFAULT_OPENCODE_GO_MODEL } from '@/constants/channelMonitor'

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), cachedPublicSettings: {} }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitorTemplate: { list: vi.fn().mockResolvedValue({ items: [] }) },
    channelMonitor: { create: vi.fn(), update: vi.fn() },
    accounts: { getById: vi.fn() },
  },
}))
vi.mock('@/api/admin/channelMonitor', () => ({ searchChannelMonitorAccounts: vi.fn().mockResolvedValue({ items: [], total: 0 }) }))
vi.mock('@/api/keys', () => ({ keysAPI: { list: vi.fn().mockResolvedValue({ items: [] }) } }))
vi.mock('@/api/groups', () => ({ userGroupsAPI: { getUserGroupRates: vi.fn().mockResolvedValue({}) } }))
vi.mock('@/components/common/BaseDialog.vue', () => ({
  default: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
}))

import MonitorFormDialog from '@/components/admin/monitor/MonitorFormDialog.vue'

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en: {} } })

describe('V11 review regression checks', () => {
  it('derives composite route target platforms from catalog including all 5 new platforms', () => {
    for (const p of ['minimax', 'command_code', 'cline', 'typesafe', 'opencode_go']) {
      expect(COMPOSITE_ROUTE_TARGET_PLATFORMS).toContain(p)
    }
    expect(COMPOSITE_ROUTE_TARGET_PLATFORMS).not.toContain('ollama')
    expect(COMPOSITE_ROUTE_TARGET_PLATFORMS).not.toContain('seedace')
  })

  it('clears previous default model when switching minimax/opencode_go to grok and preserves custom model', async () => {
    const wrapper = mount(MonitorFormDialog, {
      props: { show: true, monitor: null },
      global: {
        plugins: [i18n],
        stubs: { Toggle: true, Select: true, ModelTagInput: true, MonitorKeyPickerDialog: true, MonitorAdvancedRequestConfig: true, ProviderIcon: true },
      },
    })
    await flushPromises()
    const modelInput = wrapper.get('[data-testid="monitor-primary-model"]')

    await wrapper.get('[data-testid="monitor-provider-minimax"]').trigger('click')
    expect((modelInput.element as HTMLInputElement).value).toBe(DEFAULT_MINIMAX_MODEL)

    await wrapper.get('[data-testid="monitor-provider-grok"]').trigger('click')
    expect((modelInput.element as HTMLInputElement).value).toBe(DEFAULT_GROK_MODEL)

    await wrapper.get('[data-testid="monitor-provider-opencode_go"]').trigger('click')
    expect((modelInput.element as HTMLInputElement).value).toBe(DEFAULT_OPENCODE_GO_MODEL)

    await modelInput.setValue('my-custom-model')
    await wrapper.get('[data-testid="monitor-provider-grok"]').trigger('click')
    expect((modelInput.element as HTMLInputElement).value).toBe('my-custom-model')
  })
})
