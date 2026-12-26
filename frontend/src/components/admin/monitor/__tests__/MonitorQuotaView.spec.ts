import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { createI18n } from 'vue-i18n'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ChannelMonitor, ChannelMonitorQuotaSnapshot } from '@/api/admin/channelMonitor'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import MonitorQuotaView from '../MonitorQuotaView.vue'
import ChannelMonitorView from '@/views/admin/ChannelMonitorView.vue'

// Go checks the production List/Get quota_snapshot against the same wire fixture.
const wireFixtures = JSON.parse(readFileSync(resolve(import.meta.dirname,
  '../../../../../../backend/internal/server/routes/testdata/v09_t44_quota_snapshots.json',
), 'utf8')) as { provider: ChannelMonitor['provider']; quota_snapshot: ChannelMonitorQuotaSnapshot; labels: string[] }[]

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en, 'zh-CN': zh } })
const monitor = (quotaSummary?: unknown): Pick<ChannelMonitor, 'mode' | 'quota_snapshot'> => ({
  mode: 'quota',
  quota_snapshot: quotaSummary === undefined
    ? { state: 'fresh' }
    : { state: 'fresh', quota_summary: quotaSummary as NonNullable<ChannelMonitor['quota_snapshot']>['quota_summary'] },
})
const mountQuota = (showQuota: boolean, summary?: unknown) => mount(MonitorQuotaView, {
  props: { showQuota, monitor: monitor(summary) },
  global: { plugins: [i18n] },
})

const { list, settings } = vi.hoisted(() => ({ list: vi.fn(), settings: { showQuota: true } }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitor: { list, runNow: vi.fn(), duplicate: vi.fn(), del: vi.fn() },
    channelMonitorTemplate: { list: vi.fn().mockResolvedValue({ items: [] }) },
  },
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ cachedPublicSettings: { channel_monitor_show_quota: settings.showQuota }, showError: vi.fn(), showSuccess: vi.fn() }),
}))
vi.mock('@/composables/useChannelMonitorFormat', () => ({
  useChannelMonitorFormat: () => ({ providerLabel: (x: string) => x, providerBadgeClass: () => '', formatLatency: () => '-', formatAvailability: () => '-' }),
}))

const channelMonitor = (mode: ChannelMonitor['mode'], quotaSummary?: unknown): ChannelMonitor => ({
  id: 3, name: 'fixture', provider: 'kimi', mode, api_mode: 'chat_completions', endpoint: '', api_key_masked: '',
  primary_model: 'fixture-model', extra_models: [], group_name: '', enabled: true, interval_seconds: 60, jitter_seconds: 0,
  last_checked_at: null, created_by: 1, created_at: '', updated_at: '', primary_status: 'operational',
  primary_latency_ms: 12, availability_7d: 100, extra_models_status: [], template_id: null, extra_headers: {},
  body_override_mode: 'off', body_override: null,
  quota_snapshot: { state: 'fresh', quota_summary: quotaSummary } as ChannelMonitor['quota_snapshot'],
})

const mountChannelMonitorView = () => mount(ChannelMonitorView, {
  global: {
    plugins: [i18n],
    stubs: {
      AppLayout: { template: '<main><slot /></main>' },
      TablePageLayout: { template: '<div><slot name="filters"/><slot name="table"/><slot name="pagination"/></div>' },
      MonitorFiltersBar: true, MonitorFormDialog: true, MonitorTemplateManagerDialog: true,
      MonitorRunResultDialog: true, ConfirmDialog: true, EmptyState: true, HelpTooltip: { template: '<span><slot/><slot name="trigger"/></span>' }, Icon: true, Toggle: true,
      MonitorActionsCell: true, Pagination: true,
      MonitorPrimaryModelCell: { props: ['row'], template: '<span data-testid="primary-model">{{ row.primary_model }}</span>' },
      DataTable: {
        props: ['data', 'columns'],
        template: '<div><div v-for="row in data" :key="row.id"><slot name="cell-primary_model" :row="row"/><slot name="cell-provider" :row="row"/><slot name="cell-availability_7d" :row="row"/><slot name="cell-latency" :row="row"/><slot name="cell-enabled" :row="row"/><slot name="cell-actions" :row="row"/></div></div>',
      },
    },
  },
})

describe('MonitorQuotaView', () => {
  beforeEach(() => {
    settings.showQuota = true
    list.mockReset()
  })

  it.each(wireFixtures)('renders the management List/Get snapshot for $provider', ({ quota_snapshot, labels }) => {
    const wrapper = mount(MonitorQuotaView, {
      props: { showQuota: true, monitor: { mode: 'quota', quota_snapshot } },
      global: { plugins: [i18n] },
    })
    const rows = wrapper.get('[data-testid="monitor-quota"]').element.children
    expect(rows).toHaveLength(labels.length + 1)
    quota_snapshot.quota_summary?.forEach((window, index) => {
      const row = rows[index + 1]
      expect(row.textContent).toContain(labels[index])
      const percent = window.utilization
      expect(row.textContent).toContain(percent == null ? 'Usage unavailable' : `${percent}%`)
      expect(row.querySelector('time')?.getAttribute('datetime') ?? null).toBe(window.resets_at ?? null)
    })
    wrapper.unmount()
  })

  it('hides the quota area when the setting is off', () => {
    const wrapper = mountQuota(false, [{ window: '5h', utilization: 30, resets_at: null }])
    expect(wrapper.find('[data-testid="monitor-quota"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('renders only returned windows and preserves the quota monitor mode', () => {
    const wrapper = mountQuota(true, [{ window: '7d', utilization: 64, resets_at: null }])
    expect(wrapper.text()).toContain('7d')
    expect(wrapper.text()).toContain('64%')
    expect(wrapper.text()).not.toContain('5h')
    expect((wrapper.props('monitor') as ChannelMonitor).mode).toBe('quota')
    wrapper.unmount()
  })

  it('keeps returned unavailable windows static and filters invalid entries', () => {
    const wrapper = mountQuota(true, [
      { window: '5h', utilization: null, resets_at: 'invalid' },
      { window: '30d', utilization: 50, resets_at: null },
      { window: '7d', utilization: 101, resets_at: null },
    ])
    expect(wrapper.text()).toContain('5h · Usage unavailable')
    expect(wrapper.text()).toContain('7d · Usage unavailable')
    expect(wrapper.text()).not.toContain('30d')
    expect(wrapper.findAll('time')).toHaveLength(0)
    wrapper.unmount()
  })

  it('does not render a quota section for absent summaries', () => {
    const wrapper = mountQuota(true)
    expect(wrapper.find('[data-testid="monitor-quota"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('wires quota view beneath the model and forwards monitor mode and setting state', async () => {
    const row = channelMonitor('quota', [{ window: '5h', utilization: 33, resets_at: null }])
    list.mockResolvedValueOnce({ items: [row], total: 1 })
    const wrapper = mountChannelMonitorView()
    await flushPromises()
    const quota = wrapper.findComponent(MonitorQuotaView)
    expect(quota.exists()).toBe(true)
    expect(quota.props('monitor')).toEqual(row)
    expect(quota.props('monitor').mode).toBe('quota')
    expect(quota.props('showQuota')).toBe(true)
    expect(wrapper.get('[data-testid="primary-model"]').element.nextElementSibling?.getAttribute('data-testid')).toBe('monitor-quota')
    wrapper.unmount()
  })

  it('passes the disabled setting through and hides quota details in the admin row', async () => {
    settings.showQuota = false
    list.mockResolvedValueOnce({ items: [channelMonitor('quota', [{ window: '5h', utilization: 33, resets_at: null }])], total: 1 })
    const wrapper = mountChannelMonitorView()
    await flushPromises()
    const quota = wrapper.findComponent(MonitorQuotaView)
    expect(quota.props('showQuota')).toBe(false)
    expect(wrapper.find('[data-testid="monitor-quota"]').exists()).toBe(false)
    wrapper.unmount()
  })
})
