import { createI18n } from 'vue-i18n'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import en from '@/i18n/locales/en'
import ChannelMonitorView from '@/views/admin/ChannelMonitorView.vue'
import MonitorQuotaView from '@/components/admin/monitor/MonitorQuotaView.vue'

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  showQuota: true,
}))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitor: { list: mocks.list },
    channelMonitorTemplate: { list: vi.fn().mockResolvedValue({ items: [] }) },
  },
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    cachedPublicSettings: { channel_monitor_show_quota: mocks.showQuota },
    showError: vi.fn(),
    showSuccess: vi.fn(),
  }),
}))

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en }, missingWarn: false })

function monitor(mode: ChannelMonitor['mode']): ChannelMonitor {
  return {
    id: mode === 'active' ? 1 : mode === 'passive' ? 2 : 3,
    name: `${mode} monitor`,
    provider: 'kimi',
    mode,
    api_mode: 'chat_completions',
    endpoint: '',
    api_key_masked: '',
    primary_model: 'fixture-model',
    extra_models: [],
    group_name: '',
    enabled: true,
    interval_seconds: 60,
    jitter_seconds: 0,
    last_checked_at: null,
    created_by: 1,
    created_at: '',
    updated_at: '',
    primary_status: 'operational',
    primary_latency_ms: 12,
    availability_7d: 100,
    extra_models_status: [],
    template_id: null,
    extra_headers: {},
    body_override_mode: 'off',
    body_override: null,
    quota_snapshot: { state: 'fresh', quota_summary: [{ window: '5h', utilization: 33, resets_at: null }] },
  }
}

function mountView() {
  return mount(ChannelMonitorView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<main><slot /></main>' },
        TablePageLayout: { template: '<div><slot name="filters"/><slot name="table"/><slot name="pagination"/></div>' },
        MonitorFiltersBar: true,
        MonitorFormDialog: true,
        MonitorTemplateManagerDialog: true,
        MonitorRunResultDialog: true,
        ConfirmDialog: true,
        EmptyState: true,
        HelpTooltip: { template: '<span><slot/><slot name="trigger"/></span>' },
        Icon: true,
        Toggle: true,
        MonitorActionsCell: true,
        Pagination: true,
        MonitorPrimaryModelCell: { props: ['row'], template: '<span>{{ row.primary_model }}</span>' },
        DataTable: {
          props: ['data'],
          template: '<div><div v-for="row in data" :key="row.id"><slot name="cell-provider" :row="row"/><slot name="cell-primary_model" :row="row"/></div></div>',
        },
      },
    },
  })
}

beforeEach(() => {
  vi.resetAllMocks()
  mocks.showQuota = true
  mocks.list.mockResolvedValue({ items: [monitor('active'), monitor('passive'), monitor('quota')], total: 3 })
})

describe('ChannelMonitorView mode badges', () => {
  it('renders localized badges and styles for active, passive, and quota modes without upstream-only fields', async () => {
    const wrapper = mountView()
    await flushPromises()

    const badges = wrapper.findAll('.flex.flex-col > span:nth-child(2)')
    expect(badges.map((badge) => badge.text())).toEqual([
      en.monitorCommon.mode.active,
      en.monitorCommon.mode.passive,
      en.monitorCommon.mode.quota,
    ])
    expect(badges[0].classes()).toContain('bg-gray-100')
    expect(badges[1].classes()).toContain('bg-violet-100')
    expect(badges[2].classes()).toContain('bg-blue-100')
    expect(wrapper.html()).not.toContain('check_mode')
    expect(wrapper.html()).not.toContain('quota_probe')
    wrapper.unmount()
  })

  it.each([true, false])('keeps the quota component wired when showQuota is %s', async (showQuota) => {
    mocks.showQuota = showQuota
    const wrapper = mountView()
    await flushPromises()

    const quotaView = wrapper.findComponent(MonitorQuotaView)
    expect(quotaView.exists()).toBe(true)
    expect(quotaView.props('monitor').mode).toBe('quota')
    expect(quotaView.props('showQuota')).toBe(showQuota)
    expect(wrapper.find('[data-testid="monitor-quota"]').exists()).toBe(showQuota)
    expect(wrapper.html()).not.toContain('check_mode')
    expect(wrapper.html()).not.toContain('quota_probe')
    wrapper.unmount()
  })
})
