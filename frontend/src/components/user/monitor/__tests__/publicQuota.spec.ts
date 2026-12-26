import { createPinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { status } from '@/api/channelMonitor'
import type { UserMonitorDetail, UserMonitorView } from '@/api/channelMonitor'
import MonitorDetailDialog from '@/components/user/MonitorDetailDialog.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import { useAppStore } from '@/stores/app'
import type { PublicSettings } from '@/types'
import MonitorCard from '../MonitorCard.vue'

vi.mock('@/api/channelMonitor', () => ({ status: vi.fn() }))

const item: UserMonitorView = {
  id: 42,
  name: 'Quota monitor',
  provider: 'openai',
  group_name: '',
  primary_model: 'quota',
  primary_status: 'operational',
  primary_latency_ms: null,
  primary_ping_latency_ms: null,
  availability_7d: 0,
  extra_models: [],
  timeline: [],
  quota_summary: [
    { window: '7d', utilization: null, resets_at: '2030-01-15T00:00:00Z' },
    { window: '5h', utilization: 0, resets_at: null },
  ],
}

function setupPublicSettings(showQuota?: boolean, locale = 'en') {
  const pinia = createPinia()
  const store = useAppStore(pinia)
  store.cachedPublicSettings = {
    channel_monitor_public_enabled: true,
    channel_monitor_show_quota: showQuota,
  } as PublicSettings
  const i18n = createI18n({ legacy: false, locale, messages: { en, 'zh-CN': zh } })
  return { store, plugins: [pinia, i18n] }
}

function mountCard(plugins: ReturnType<typeof setupPublicSettings>['plugins'], monitor = item) {
  return mount(MonitorCard, {
    props: { item: monitor, window: '7d', availabilityValue: null, countdownSeconds: 0 },
    global: { plugins, stubs: { ProviderIcon: true, MonitorTimeline: true } },
  })
}

describe('public channel monitor quota visibility', () => {
  it.each([undefined, false])('hides a returned summary unless explicitly enabled (%s)', (showQuota) => {
    const { plugins } = setupPublicSettings(showQuota)
    const wrapper = mountCard(plugins)
    expect(wrapper.text()).not.toContain('Quota usage')
    expect(wrapper.find('time').exists()).toBe(false)
    wrapper.unmount()
  })

  it('shows zero usage and a reset-only window on cards, and hides both when switched off', async () => {
    const { store, plugins } = setupPublicSettings(true, 'zh-CN')
    const wrapper = mountCard(plugins)
    expect(wrapper.text()).toContain('配额')
    expect(wrapper.text()).toContain('配额用量')
    expect(wrapper.text()).toContain('0%')
    expect(wrapper.text()).toContain('7d · 暂无用量数据')
    expect(wrapper.findAll('time')).toHaveLength(1)
    expect(wrapper.get('time').attributes('datetime')).toBe('2030-01-15T00:00:00Z')
    store.cachedPublicSettings!.channel_monitor_show_quota = false
    await wrapper.vm.$nextTick()
    expect(wrapper.text()).not.toContain('配额用量')
    wrapper.unmount()
  })

  it('ignores absent summaries and does not render invalid dates or percentages', async () => {
    const { plugins } = setupPublicSettings(true)
    const wrapper = mountCard(plugins, { ...item, quota_summary: undefined })
    expect(wrapper.text()).not.toContain('Quota usage')
    await wrapper.setProps({ item: {
      ...item,
      quota_summary: [{ window: '5h', utilization: 101, resets_at: 'invalid' }],
    } })
    expect(wrapper.text()).toContain('5h · Usage unavailable')
    expect(wrapper.text()).not.toContain('101%')
    expect(wrapper.find('time').exists()).toBe(false)
    wrapper.unmount()
  })

  it('renders the detail API summary and ignores a stale response after switching channels', async () => {
    const { plugins } = setupPublicSettings(true)
    const detail: UserMonitorDetail = {
      id: item.id, name: item.name, provider: item.provider, group_name: '', models: [],
      quota_summary: [{ window: '7d', utilization: 64, resets_at: null }],
    }
    let resolveStale!: (result: UserMonitorDetail) => void
    vi.mocked(status)
      .mockImplementationOnce(() => new Promise((resolve) => { resolveStale = resolve }))
      .mockResolvedValueOnce({ ...detail, id: item.id + 1 })
    const wrapper = mount(MonitorDetailDialog, {
      props: { show: true, monitorId: item.id, title: item.name },
      global: { plugins, stubs: { BaseDialog: { template: '<div><slot /></div>' } } },
    })
    await wrapper.setProps({ monitorId: item.id + 1 })
    await flushPromises()
    expect(status).toHaveBeenLastCalledWith(item.id + 1)
    expect(wrapper.text()).toContain('Quota usage')
    expect(wrapper.text()).toContain('64%')
    resolveStale({ ...detail, quota_summary: [{ window: '5h', utilization: 99, resets_at: null }] })
    await flushPromises()
    expect(wrapper.text()).toContain('64%')
    expect(wrapper.text()).not.toContain('99%')
    expect(wrapper.find('time').exists()).toBe(false)
    wrapper.unmount()
  })
})
