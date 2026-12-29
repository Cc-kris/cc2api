import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import UsageProgressBar from '../UsageProgressBar.vue'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

describe('UsageProgressBar', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-03-17T00:00:00Z'))
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it.each([
    [100, 100, 'green'], [51, 51, 'green'], [50, 50, 'amber'], [21, 21, 'amber'],
    [20, 20, 'red'], [0, 0, 'red'], [125, 100, 'green'], [-5, 0, 'red']
  ])('shows %i remaining as %i with %s fill and names the meter', (utilization, displayed, color) => {
    const wrapper = mount(UsageProgressBar, { props: {
      label: 'Req', meterLabel: 'Grok request quota remaining', utilization, remainingCapacity: true,
      color: 'indigo', resetsAt: '2026-03-17T02:30:00Z', showNowWhenIdle: true
    } })
    const meter = wrapper.get('[role="meter"]')
    expect(meter.attributes()).toMatchObject({
      'aria-label': 'Grok request quota remaining', 'aria-valuemin': '0', 'aria-valuemax': '100',
      'aria-valuenow': String(displayed), 'aria-valuetext': `${displayed}%`
    })
    expect(meter.attributes('tabindex')).toBeUndefined()
    expect(meter.get('div').classes()).toContain(`bg-${color}-700`)
    expect(meter.get('div').classes()).toContain(`dark:bg-${color}-400`)
    expect(meter.get('div').attributes('style')).toBe(`width: ${displayed}%;`)
    expect(wrapper.text()).toContain(`${displayed}%`)
    expect(wrapper.text()).toContain('2h 30m')
    wrapper.unmount()
  })

  it('keeps overflow text and reset in consumed mode', () => {
    const wrapper = mount(UsageProgressBar, { props: {
      label: '5h', utilization: 120, color: 'indigo', resetsAt: '2026-03-17T02:30:00Z'
    } })
    expect(wrapper.text()).toContain('120%')
    expect(wrapper.text()).toContain('2h 30m')
    expect(wrapper.get('.bg-red-500').attributes('style')).toBe('width: 100%;')
    expect(wrapper.find('[role="meter"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('showNowWhenIdle=true 且利用率为 0 但有未来 resetsAt 时显示倒计时', () => {
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: '5h',
        utilization: 0,
        resetsAt: '2026-03-17T02:30:00Z',
        showNowWhenIdle: true,
        color: 'indigo'
      }
    })

    expect(wrapper.text()).toContain('2h 30m')
    expect(wrapper.text()).not.toContain('usage.resetNow')
    wrapper.unmount()
  })

  it('showNowWhenIdle=true 且无 resetsAt 时显示 usage.resetNow', () => {
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: '5h',
        utilization: 0,
        resetsAt: null,
        showNowWhenIdle: true,
        color: 'indigo'
      }
    })

    expect(wrapper.text()).toContain('usage.resetNow')
    wrapper.unmount()
  })

  it('refreshes countdown and pauses/resumes timer on visibilitychange', async () => {
    const hiddenSpy = vi.spyOn(document, 'hidden', 'get')
    hiddenSpy.mockReturnValue(false)
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: '5h',
        utilization: 12,
        resetsAt: '2026-03-17T02:30:00Z',
        color: 'indigo'
      }
    })

    expect(wrapper.text()).toContain('2h 30m')
    hiddenSpy.mockReturnValue(true)
    document.dispatchEvent(new Event('visibilitychange'))
    vi.setSystemTime(new Date('2026-03-17T01:00:00Z'))
    await vi.advanceTimersByTimeAsync(120_000)
    // While hidden, timer is paused so displayed countdown stays stale until visible.
    expect(wrapper.text()).toContain('2h 30m')

    hiddenSpy.mockReturnValue(false)
    document.dispatchEvent(new Event('visibilitychange'))
    await wrapper.vm.$nextTick()
    expect(wrapper.text()).toContain('1h 28m')
    hiddenSpy.mockRestore()
    wrapper.unmount()
  })

  it('showNowWhenIdle=true 但利用率大于 0 时显示倒计时', () => {
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: '7d',
        utilization: 12,
        resetsAt: '2026-03-17T02:30:00Z',
        showNowWhenIdle: true,
        color: 'emerald'
      }
    })

    expect(wrapper.text()).toContain('2h 30m')
    expect(wrapper.text()).not.toContain('usage.resetNow')
  })

  it('showNowWhenIdle=false 时保持原有倒计时行为', () => {
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: '1d',
        utilization: 0,
        resetsAt: '2026-03-17T02:30:00Z',
        showNowWhenIdle: false,
        color: 'indigo'
      }
    })

    expect(wrapper.text()).toContain('2h 30m')
    expect(wrapper.text()).not.toContain('usage.resetNow')
  })

  it('resetsAt 已过期且利用率大于 0 时显示「待刷新」', () => {
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: '5h',
        utilization: 53,
        resetsAt: '2026-03-16T22:00:00Z',
        color: 'indigo'
      }
    })

    expect(wrapper.text()).toContain('usage.resetPending')
    expect(wrapper.text()).not.toContain('usage.resetNow')
  })

  it('resetsAt 已过期且利用率为 0 时仍显示「现在」', () => {
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: '5h',
        utilization: 0,
        resetsAt: '2026-03-16T22:00:00Z',
        color: 'indigo'
      }
    })

    expect(wrapper.text()).toContain('usage.resetNow')
    expect(wrapper.text()).not.toContain('usage.resetPending')
  })

  it('remainingCapacity 模式下 resetsAt 已过期且剩余量大于 0 时仍显示「现在」', () => {
    const wrapper = mount(UsageProgressBar, {
      props: {
        label: 'Req',
        utilization: 80,
        resetsAt: '2026-03-16T22:00:00Z',
        remainingCapacity: true,
        color: 'indigo'
      }
    })

    expect(wrapper.text()).toContain('usage.resetNow')
    expect(wrapper.text()).not.toContain('usage.resetPending')
  })
})
