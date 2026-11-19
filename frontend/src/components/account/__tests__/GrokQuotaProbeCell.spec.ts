import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import GrokQuotaProbeCell from '../GrokQuotaProbeCell.vue'
import type { GrokQuotaProbeResult } from '@/api/admin/grok'
import type { Account } from '@/types'

const { queryQuota } = vi.hoisted(() => ({
  queryQuota: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    grok: { queryQuota }
  }
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params?.result != null ? `${key}: ${params.result}` :
        params?.percent == null ? key : `${key}:${params.percent}`
  })
}))

const account = {
  id: 99,
  platform: 'grok',
  type: 'oauth'
} as Account

function resultWithWeeklyUsage(percent: number): GrokQuotaProbeResult {
  return {
    source: 'hybrid_probe',
    billing: { period_type: 'weekly', usage_percent: percent },
    headers_observed: false,
    reset_supported: false,
    fetched_at: 1
  }
}

describe('GrokQuotaProbeCell', () => {
  beforeEach(() => {
    queryQuota.mockReset()
  })

  it('keeps billing data while exposing a failed Free quota fallback', async () => {
    queryQuota.mockResolvedValue({
      ...resultWithWeeklyUsage(31),
      probe_error: 'upstream returned 402 for probe model "grok-4.5"'
    })
    const wrapper = mount(GrokQuotaProbeCell, { props: { account } })

    await wrapper.get('button').trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('upstream returned 402 for probe model "grok-4.5"')
    expect(wrapper.text()).toContain('admin.accounts.usageWindow.grokWeeklyUsage:31')
    wrapper.unmount()
  })

  it.each(['resolves', 'rejects'])('ignores an old account probe that %s during the current probe', async (outcome) => {
    const oldProbe = Promise.withResolvers<GrokQuotaProbeResult>()
    const currentProbe = Promise.withResolvers<GrokQuotaProbeResult>()
    queryQuota.mockReturnValueOnce(oldProbe.promise).mockReturnValueOnce(currentProbe.promise)
    const wrapper = mount(GrokQuotaProbeCell, { props: { account } })

    await wrapper.get('button').trigger('click')
    await wrapper.setProps({ account: { ...account, id: 100 } })
    await wrapper.get('button').trigger('click')
    expect(queryQuota.mock.calls).toEqual([[99], [100]])

    if (outcome === 'resolves') oldProbe.resolve(resultWithWeeklyUsage(88))
    else oldProbe.reject(new Error('Old account probe failed'))
    await flushPromises()

    expect(wrapper.text()).not.toContain('grokWeeklyUsage')
    expect(wrapper.text()).not.toContain('Old account probe failed')
    expect(wrapper.get('button').element.disabled).toBe(true)

    currentProbe.resolve(resultWithWeeklyUsage(12))
    await flushPromises()
    expect(wrapper.text()).toContain('admin.accounts.usageWindow.grokWeeklyUsage:12')
    expect(wrapper.get('button').element.disabled).toBe(false)
    wrapper.unmount()
  })

  it('does not carry the previous result into a failed retry on the same account', async () => {
    queryQuota.mockResolvedValueOnce(resultWithWeeklyUsage(88))
      .mockRejectedValueOnce(new Error('Current probe failed'))
    const wrapper = mount(GrokQuotaProbeCell, { props: { account } })

    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('admin.accounts.usageWindow.grokWeeklyUsage:88')

    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('Current probe failed')
    expect(wrapper.text()).not.toContain('grokWeeklyUsage')
    wrapper.unmount()
  })
})
