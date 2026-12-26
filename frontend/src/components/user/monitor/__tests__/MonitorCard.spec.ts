import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import type { UserMonitorView } from '@/api/channelMonitor'
import MonitorCard from '../MonitorCard.vue'
import MonitorTimeline from '../MonitorTimeline.vue'

vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

describe('MonitorCard T37 timeline', () => {
  it('contains horizontal scroll in the timeline while preserving the card click and timeline data', async () => {
    const item: UserMonitorView = {
      id: 1, name: 'Monitor', provider: 'openai', group_name: '', primary_model: 'model',
      primary_status: 'operational', primary_latency_ms: 1, primary_ping_latency_ms: 1,
      availability_7d: 100, extra_models: [],
      timeline: [{ status: 'operational', latency_ms: 1, ping_latency_ms: 1, checked_at: '2026-09-01T00:00:00Z' }],
    }
    const wrapper = mount(MonitorCard, {
      props: { item, window: '7d', availabilityValue: 100, countdownSeconds: 12 },
      global: { stubs: { ProviderIcon: true, MonitorMetricPair: true, MonitorAvailabilityRow: true, MonitorQuotaSummary: true } },
    })
    const timeline = wrapper.getComponent(MonitorTimeline)
    expect(timeline.props('buckets')).toEqual(item.timeline)
    expect(timeline.props('countdownSeconds')).toBe(12)
    expect(timeline.element.parentElement?.classList).toContain('overflow-x-auto')
    expect(wrapper.classes()).toContain('min-w-0')
    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('click')).toHaveLength(1)
    wrapper.unmount()
  })
})
