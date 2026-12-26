import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import MonitorDetailDialog from '../MonitorDetailDialog.vue'

vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/api/channelMonitor', () => ({ status: async () => ({ models: [{
  model: 'long-upstream-model', latest_status: 'operational', latest_latency_ms: 5,
  availability_7d: 100, availability_15d: 100, availability_30d: 100, avg_latency_7d_ms: 5,
}] }) }))

describe('MonitorDetailDialog T37 layout', () => {
  it('contains the scrollable data table without breaking dialog controls', async () => {
    const wrapper = mount(MonitorDetailDialog, {
      props: { show: true, monitorId: 1, title: 'Details' },
      global: { stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        MonitorQuotaSummary: true,
      } },
    })
    await flushPromises()
    const table = wrapper.get('table')
    expect(table.text()).toContain('long-upstream-model')
    expect(table.element.parentElement?.classList).toContain('overflow-x-auto')
    expect(table.element.parentElement?.classList).toContain('min-w-0')
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('close')).toHaveLength(1)
    wrapper.unmount()
  })
})
