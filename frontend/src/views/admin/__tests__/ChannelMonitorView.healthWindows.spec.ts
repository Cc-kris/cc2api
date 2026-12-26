import { createI18n } from 'vue-i18n'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ChannelMonitorView from '@/views/admin/ChannelMonitorView.vue'
import MonitorPrimaryModelCell from '@/components/admin/monitor/MonitorPrimaryModelCell.vue'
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

function baseMonitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 1,
    name: 'Monitor',
    provider: 'openai',
    mode: 'active',
    api_mode: 'chat_completions',
    endpoint: 'https://example.com',
    api_key_masked: 'sk-***',
    primary_model: 'gpt-4o',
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
    primary_latency_ms: 120,
    availability_7d: 100,
    extra_models_status: [],
    template_id: null,
    extra_headers: {},
    body_override_mode: 'off',
    body_override: null,
    ...overrides,
  }
}

beforeEach(() => {
  vi.resetAllMocks()
  mocks.showQuota = true
})

describe('admin channel monitor health_windows', () => {
  it('renders unknown dash + hint, known 0%, known 97.5%, and keeps quota summary intact', async () => {
    const i18n = createI18n({ legacy: false, locale: 'en', messages: { en, zh }, missingWarn: false })
    mocks.list.mockResolvedValue({
      items: [
        baseMonitor({
          id: 1,
          name: 'insufficient',
          availability_7d: 100,
          health_windows: [{ days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 }],
        }),
        baseMonitor({
          id: 2,
          name: 'zero-pct',
          availability_7d: 0,
          health_windows: [{ days: 7, status: 'known', availability_pct: 0, sample_count: 10, minimum_sample: 10 }],
        }),
        baseMonitor({
          id: 3,
          name: 'quota-monitor',
          mode: 'quota',
          primary_model: 'quota',
          primary_status: 'degraded',
          availability_7d: 0,
          health_windows: [{ days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 }],
          quota_snapshot: { state: 'fresh', quota_summary: [{ window: '5h', utilization: 42, resets_at: null }] },
        }),
      ],
      total: 3,
    })

    const wrapper = mount(ChannelMonitorView, {
      global: {
        plugins: [i18n],
        stubs: {
          AppLayout: { template: '<main><slot /></main>' },
          TablePageLayout: { template: '<div><slot name="table"/></div>' },
          MonitorFiltersBar: true,
          MonitorFormDialog: true,
          MonitorTemplateManagerDialog: true,
          MonitorRunResultDialog: true,
          ConfirmDialog: true,
          EmptyState: true,
          HelpTooltip: { template: '<div><slot name="trigger"/><slot/></div>' },
          Icon: true,
          Toggle: true,
          MonitorActionsCell: true,
          Pagination: true,
          DataTable: {
            props: ['data'],
            template: '<div><div v-for="row in data" :key="row.id" :data-row="row.name"><slot name="cell-primary_model" :row="row"/><slot name="cell-availability_7d" :row="row"/></div></div>',
          },
        },
      },
    })
    await flushPromises()

    const insufficient = wrapper.get('[data-row="insufficient"]')
    expect(insufficient.get('[data-testid="availability-value"]').text()).toBe('—')
    expect(insufficient.get('[data-testid="availability-sample-hint"]').text()).toBe('Insufficient samples (3/10)')

    const zeroPct = wrapper.get('[data-row="zero-pct"]')
    expect(zeroPct.get('[data-testid="availability-value"]').text()).toBe('0.00%')
    expect(zeroPct.find('[data-testid="availability-sample-hint"]').exists()).toBe(false)

    const quotaRow = wrapper.get('[data-row="quota-monitor"]')
    expect(quotaRow.get('[data-testid="availability-value"]').text()).toBe('—')
    expect(quotaRow.get('[data-testid="availability-sample-hint"]').text()).toBe('Insufficient samples (3/10)')
    expect(quotaRow.text()).toContain('Quota fresh')
    expect(quotaRow.text()).toContain('Degraded')
    expect(quotaRow.findComponent(MonitorQuotaView).exists()).toBe(true)
    expect(quotaRow.find('[data-testid="monitor-quota"]').exists()).toBe(true)
    expect(quotaRow.text()).toContain('42%')

    wrapper.unmount()
  })

  it('renders primary and extra model health_windows independently in MonitorPrimaryModelCell', () => {
    const i18n = createI18n({ legacy: false, locale: 'zh', messages: { en, zh }, missingWarn: false })
    const row = baseMonitor({
      primary_model: 'primary-m',
      extra_models: ['extra-unknown', 'extra-zero'],
      health_windows: [{ days: 7, status: 'known', availability_pct: 97.5, sample_count: 10, minimum_sample: 10 }],
      extra_models_status: [
        {
          model: 'extra-unknown',
          status: 'operational',
          latency_ms: 50,
          health_windows: [{ days: 7, status: 'unknown', availability_pct: null, sample_count: 2, minimum_sample: 10 }],
        },
        {
          model: 'extra-zero',
          status: 'failed',
          latency_ms: null,
          health_windows: [{ days: 7, status: 'known', availability_pct: 0, sample_count: 10, minimum_sample: 10 }],
        },
      ],
    })

    const wrapper = mount(MonitorPrimaryModelCell, {
      props: { row },
      global: {
        plugins: [i18n],
        stubs: { HelpTooltip: { template: '<div><slot name="trigger"/><div data-testid="tooltip"><slot/></div></div>' } },
      },
    })

    expect(wrapper.get('[data-testid="primary-health-7d"]').text()).toContain('97.50%')
    expect(wrapper.get('[data-testid="extra-health-7d-extra-unknown"]').text()).toContain('—')
    expect(wrapper.get('[data-testid="extra-health-7d-extra-unknown"]').text()).toContain('样本不足 (2/10)')
    expect(wrapper.get('[data-testid="extra-health-7d-extra-zero"]').text()).toContain('0.00%')
    expect(wrapper.get('[data-testid="extra-health-7d-extra-zero"]').text()).not.toContain('样本不足')
    wrapper.unmount()
  })
})
