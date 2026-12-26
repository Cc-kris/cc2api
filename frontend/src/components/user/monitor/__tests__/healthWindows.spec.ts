import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { list, status } from '@/api/channelMonitor'
import type { UserMonitorDetail, UserMonitorView } from '@/api/channelMonitor'
import MonitorDetailDialog from '@/components/user/MonitorDetailDialog.vue'
import ChannelStatusView from '@/views/user/ChannelStatusView.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import { useAppStore } from '@/stores/app'
import type { PublicSettings } from '@/types'
import MonitorCard from '../MonitorCard.vue'
import MonitorCardGrid from '../MonitorCardGrid.vue'

vi.mock('@/api/channelMonitor', () => ({ list: vi.fn(), status: vi.fn() }))

function makePlugins(locale: 'en' | 'zh' = 'en', showQuota = true) {
  const pinia = createPinia()
  const store = useAppStore(pinia)
  store.cachedPublicSettings = {
    channel_monitor_public_enabled: true,
    channel_monitor_show_quota: showQuota,
  } as PublicSettings
  const i18n = createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false })
  return [pinia, i18n]
}

beforeEach(() => {
  vi.resetAllMocks()
})

describe('user monitor health_windows', () => {
  it('renders dash without % for unknown windows, 0.00% for known zero, independent extra models, and keeps quota_summary', async () => {
    const item: UserMonitorView = {
      id: 1,
      name: 'Quota & Multi-model',
      provider: 'openai',
      group_name: '',
      primary_model: 'gpt-primary',
      primary_status: 'operational',
      primary_latency_ms: 100,
      primary_ping_latency_ms: 20,
      availability_7d: 100,
      health_windows: [
        { days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 },
        { days: 15, status: 'known', availability_pct: 0, sample_count: 10, minimum_sample: 10 },
        { days: 30, status: 'known', availability_pct: 95.5, sample_count: 30, minimum_sample: 10 },
      ],
      extra_models: [
        {
          model: 'gpt-extra',
          status: 'failed',
          latency_ms: null,
          health_windows: [
            { days: 7, status: 'known', availability_pct: 0, sample_count: 10, minimum_sample: 10 },
            { days: 15, status: 'unknown', availability_pct: null, sample_count: 4, minimum_sample: 10 },
            { days: 30, status: 'known', availability_pct: 80, sample_count: 15, minimum_sample: 10 },
          ],
        },
      ],
      timeline: [],
      quota_summary: [{ window: '5h', utilization: 25, resets_at: null }],
    }

    const wrapper = mount(MonitorCardGrid, {
      props: { items: [item], window: '7d', countdownSeconds: 10, loading: false, detailCache: {} },
      global: { plugins: makePlugins('en', true), stubs: { ProviderIcon: true, MonitorTimeline: true } },
    })

    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('—')
    expect(wrapper.text()).not.toContain('—%')
    expect(wrapper.get('[data-testid="availability-row-sample-hint"]').text()).toBe('Insufficient samples (3/10)')
    expect(wrapper.get('[data-testid="card-extra-health-gpt-extra"]').text()).toContain('0.00%')
    expect(wrapper.text()).toContain('Quota usage')
    expect(wrapper.text()).toContain('25%')

    await wrapper.setProps({ window: '15d' })
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('0.00')
    expect(wrapper.find('[data-testid="availability-row-sample-hint"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="card-extra-health-gpt-extra"]').text()).toContain('—')
    expect(wrapper.get('[data-testid="card-extra-health-gpt-extra"]').text()).toContain('Insufficient samples (4/10)')

    await wrapper.setProps({ window: '30d' })
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('95.50')
    expect(wrapper.get('[data-testid="card-extra-health-gpt-extra"]').text()).toContain('80.00%')

    wrapper.unmount()
  })

  it('falls back to legacy availability fields when health_windows is omitted', async () => {
    const item: UserMonitorView = {
      id: 2,
      name: 'Legacy monitor',
      provider: 'anthropic',
      group_name: '',
      primary_model: 'claude-legacy',
      primary_status: 'operational',
      primary_latency_ms: 80,
      primary_ping_latency_ms: 15,
      availability_7d: 98.25,
      extra_models: [],
      timeline: [],
    }
    const detail: UserMonitorDetail = {
      id: 2,
      name: 'Legacy monitor',
      provider: 'anthropic',
      group_name: '',
      models: [{
        model: 'claude-legacy',
        latest_status: 'operational',
        latest_latency_ms: 80,
        availability_7d: 98.25,
        availability_15d: 91.5,
        availability_30d: 89,
        avg_latency_7d_ms: 80,
      }],
    }
    const wrapper = mount(MonitorCardGrid, {
      props: { items: [item], window: '7d', countdownSeconds: 10, loading: false, detailCache: { 2: detail } },
      global: { plugins: makePlugins('en', false), stubs: { ProviderIcon: true, MonitorTimeline: true } },
    })

    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('98.25')
    await wrapper.setProps({ window: '15d' })
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('91.50')
    await wrapper.setProps({ window: '30d' })
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('89.00')
    wrapper.unmount()
  })

  it('renders independent 7/15/30d health_windows per model in MonitorDetailDialog and preserves quota_summary', async () => {
    vi.mocked(status).mockResolvedValueOnce({
      id: 9,
      name: 'Detail monitor',
      provider: 'openai',
      group_name: '',
      models: [
        {
          model: 'primary-m',
          latest_status: 'operational',
          latest_latency_ms: 10,
          availability_7d: 100,
          availability_15d: 100,
          availability_30d: 100,
          avg_latency_7d_ms: 10,
          health_windows: [
            { days: 7, status: 'unknown', availability_pct: null, sample_count: 9, minimum_sample: 10 },
            { days: 15, status: 'known', availability_pct: 0, sample_count: 10, minimum_sample: 10 },
            { days: 30, status: 'known', availability_pct: 97.5, sample_count: 20, minimum_sample: 10 },
          ],
        },
        {
          model: 'extra-m',
          latest_status: 'failed',
          latest_latency_ms: null,
          availability_7d: 0,
          availability_15d: 0,
          availability_30d: 0,
          avg_latency_7d_ms: null,
          health_windows: [
            { days: 7, status: 'known', availability_pct: 0, sample_count: 10, minimum_sample: 10 },
            { days: 15, status: 'unknown', availability_pct: null, sample_count: 10, minimum_sample: 20 },
            { days: 30, status: 'unknown', availability_pct: null, sample_count: 0, minimum_sample: 20 },
          ],
        },
      ],
      quota_summary: [{ window: '7d', utilization: 64, resets_at: null }],
    })

    const wrapper = mount(MonitorDetailDialog, {
      props: { show: true, monitorId: 9, title: 'Detail monitor' },
      global: { plugins: makePlugins('zh', true), stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } },
    })
    await flushPromises()

    expect(wrapper.get('[data-testid="model-primary-m-window-7"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="model-primary-m-window-7-hint"]').text()).toBe('样本不足 (9/10)')
    expect(wrapper.get('[data-testid="model-primary-m-window-15"]').text()).toBe('0.00%')
    expect(wrapper.get('[data-testid="model-primary-m-window-30"]').text()).toBe('97.50%')

    expect(wrapper.get('[data-testid="model-extra-m-window-7"]').text()).toBe('0.00%')
    expect(wrapper.get('[data-testid="model-extra-m-window-15"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="model-extra-m-window-15-hint"]').text()).toBe('样本不足 (10/20)')
    expect(wrapper.get('[data-testid="model-extra-m-window-30"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="model-extra-m-window-30-hint"]').text()).toBe('样本不足 (0/20)')

    expect(wrapper.text()).toContain('配额用量')
    expect(wrapper.text()).toContain('64%')
    wrapper.unmount()
  })

  it('prefers latest list health_windows over stale detailCache across 7d/15d/30d for known→unknown and unknown→known', async () => {
    const item: UserMonitorView = {
      id: 7,
      name: 'Conflict monitor',
      provider: 'openai',
      group_name: '',
      primary_model: 'gpt-conflict',
      primary_status: 'operational',
      primary_latency_ms: 90,
      primary_ping_latency_ms: 15,
      availability_7d: 100,
      health_windows: [
        { days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 },
        { days: 15, status: 'known', availability_pct: 92.5, sample_count: 15, minimum_sample: 10 },
        // 30d intentionally omitted to verify fallback to detailCache
      ],
      extra_models: [],
      timeline: [],
    }
    const staleDetail: UserMonitorDetail = {
      id: 7,
      name: 'Conflict monitor',
      provider: 'openai',
      group_name: '',
      models: [{
        model: 'gpt-conflict',
        latest_status: 'operational',
        latest_latency_ms: 90,
        availability_7d: 100,
        availability_15d: 0,
        availability_30d: 88,
        avg_latency_7d_ms: 90,
        health_windows: [
          { days: 7, status: 'known', availability_pct: 100, sample_count: 10, minimum_sample: 10 },
          { days: 15, status: 'unknown', availability_pct: null, sample_count: 2, minimum_sample: 10 },
          { days: 30, status: 'known', availability_pct: 88, sample_count: 20, minimum_sample: 10 },
        ],
      }],
    }
    const wrapper = mount(MonitorCardGrid, {
      props: { items: [item], window: '7d', countdownSeconds: 10, loading: false, detailCache: { 7: staleDetail } },
      global: { plugins: makePlugins('en', false), stubs: { ProviderIcon: true, MonitorTimeline: true } },
    })

    // 7d: known (stale detailCache 100%) -> unknown (fresh list 3/10)
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="availability-row-sample-hint"]').text()).toBe('Insufficient samples (3/10)')

    // 15d: unknown (stale detailCache 2/10) -> known (fresh list 92.50%)
    await wrapper.setProps({ window: '15d' })
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('92.50')
    expect(wrapper.find('[data-testid="availability-row-sample-hint"]').exists()).toBe(false)

    // 30d: missing in fresh list -> falls back to detailCache
    await wrapper.setProps({ window: '30d' })
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('88.00')
    wrapper.unmount()
  })

  it('refreshes stale detail cache when switching windows after a list refresh in ChannelStatusView', async () => {
    const baseItem: UserMonitorView = {
      id: 11,
      name: 'Legacy refresh monitor',
      provider: 'openai',
      group_name: '',
      primary_model: 'gpt-refresh',
      primary_status: 'operational',
      primary_latency_ms: 50,
      primary_ping_latency_ms: 10,
      availability_7d: 100,
      extra_models: [],
      timeline: [],
    }
    vi.mocked(list)
      .mockResolvedValueOnce({ items: [baseItem] })
      .mockResolvedValueOnce({ items: [{ ...baseItem, health_windows: [{ days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 }] }] })
      .mockResolvedValueOnce({ items: [baseItem] })
    vi.mocked(status)
      .mockResolvedValueOnce({
        id: 11,
        name: 'Legacy refresh monitor',
        provider: 'openai',
        group_name: '',
        models: [{
          model: 'gpt-refresh',
          latest_status: 'operational',
          latest_latency_ms: 50,
          availability_7d: 100,
          availability_15d: 100,
          availability_30d: 100,
          avg_latency_7d_ms: 50,
          health_windows: [{ days: 15, status: 'known', availability_pct: 100, sample_count: 10, minimum_sample: 10 }],
        }],
      })
      .mockResolvedValueOnce({
        id: 11,
        name: 'Legacy refresh monitor',
        provider: 'openai',
        group_name: '',
        models: [{
          model: 'gpt-refresh',
          latest_status: 'operational',
          latest_latency_ms: 50,
          availability_7d: 100,
          availability_15d: 0,
          availability_30d: 0,
          avg_latency_7d_ms: 50,
          health_windows: [{ days: 15, status: 'unknown', availability_pct: null, sample_count: 10, minimum_sample: 20 }],
        }],
      })

    const wrapper = mount(ChannelStatusView, {
      global: {
        plugins: makePlugins('en', false),
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          MonitorHero: {
            props: ['window'],
            emits: ['update:window', 'refresh'],
            template: '<div><button data-testid="tab-7d" @click="$emit(\'update:window\', \'7d\')" /><button data-testid="tab-15d" @click="$emit(\'update:window\', \'15d\')" /><button data-testid="refresh-btn" @click="$emit(\'refresh\')" /></div>',
          },
          MonitorDetailDialog: true,
          ProviderIcon: true,
          MonitorTimeline: true,
        },
      },
    })
    await flushPromises()

    await wrapper.get('[data-testid="tab-15d"]').trigger('click')
    await flushPromises()
    expect(status).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('100.00')

    await wrapper.get('[data-testid="tab-7d"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="refresh-btn"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="availability-row-sample-hint"]').text()).toBe('Insufficient samples (3/10)')

    await wrapper.get('[data-testid="refresh-btn"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="tab-15d"]').trigger('click')
    await flushPromises()
    expect(status).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="availability-row-sample-hint"]').text()).toBe('Insufficient samples (10/20)')
    wrapper.unmount()
  })

  it('falls back to item.health_windows in MonitorCard when availabilityUnknown prop is omitted', () => {
    const item: UserMonitorView = {
      id: 12,
      name: 'Direct card monitor',
      provider: 'openai',
      group_name: '',
      primary_model: 'gpt-card',
      primary_status: 'operational',
      primary_latency_ms: 40,
      primary_ping_latency_ms: 8,
      availability_7d: 100,
      health_windows: [
        { days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 },
      ],
      extra_models: [],
      timeline: [],
    }
    const wrapper = mount(MonitorCard, {
      props: { item, window: '7d', availabilityValue: 100, countdownSeconds: 10 },
      global: { plugins: makePlugins('en', false), stubs: { ProviderIcon: true, MonitorTimeline: true } },
    })

    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('—')
    expect(wrapper.text()).not.toContain('—%')
    expect(wrapper.get('[data-testid="availability-row-sample-hint"]').text()).toBe('Insufficient samples (3/10)')
    wrapper.unmount()
  })

  it('renders degraded status, unknown health window, and quota summary simultaneously for quota monitors', () => {
    const item: UserMonitorView = {
      id: 13,
      name: 'Quota degraded unknown',
      provider: 'openai',
      group_name: '',
      primary_model: 'quota',
      primary_status: 'degraded',
      primary_latency_ms: 120,
      primary_ping_latency_ms: 30,
      availability_7d: 100,
      health_windows: [
        { days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 },
      ],
      extra_models: [],
      timeline: [],
      quota_summary: [{ window: '5h', utilization: 25, resets_at: null }],
    }
    const wrapper = mount(MonitorCardGrid, {
      props: { items: [item], window: '7d', countdownSeconds: 10, loading: false, detailCache: {} },
      global: { plugins: makePlugins('en', true), stubs: { ProviderIcon: true, MonitorTimeline: true } },
    })

    expect(wrapper.text()).toContain('Degraded')
    expect(wrapper.get('[data-testid="availability-row-value"]').text()).toBe('—')
    expect(wrapper.text()).not.toContain('—%')
    expect(wrapper.get('[data-testid="availability-row-sample-hint"]').text()).toBe('Insufficient samples (3/10)')
    expect(wrapper.text()).toContain('Quota usage')
    expect(wrapper.text()).toContain('25%')
    wrapper.unmount()
  })
})
