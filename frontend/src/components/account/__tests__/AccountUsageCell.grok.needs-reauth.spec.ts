import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { getCurrentInstance } from 'vue'
import AccountUsageCell from '../AccountUsageCell.vue'
import type { Account, AccountUsageInfo } from '@/types'

// V06-AC40: "账号有/无 needs-reauth；两次刷新" on the frontend side. The cell
// must derive the needs-reauth state only from the usage payload, keep showing
// it across consecutive refreshes (it is never locally cleared), and only drop
// it when the backend reports a recovered account.

const { getUsage, queryQuota } = vi.hoisted(() => ({
  getUsage: vi.fn(),
  queryQuota: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { getUsage },
    grok: { queryQuota }
  }
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => getCurrentInstance()?.appContext.config.globalProperties.$i18n
      ? actual.useI18n()
      : { t: (key: string, params?: { result?: string }) => params?.result ? `${key}: ${params.result}` : key }
  }
})

function makeGrokAccount(): Account {
  return {
    id: 780,
    name: 'grok-reauth',
    platform: 'grok',
    type: 'oauth',
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    status: 'error',
    error_message: 'Token refresh failed (non-retryable): invalid_grant',
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: true,
    created_at: '2026-03-15T00:00:00Z',
    updated_at: '2026-03-15T00:00:00Z',
    schedulable: false,
    rate_limited_at: null,
    rate_limit_reset_at: null,
    overload_until: null,
    temp_unschedulable_until: null,
    temp_unschedulable_reason: null,
    session_window_start: null,
    session_window_end: null,
    session_window_status: null
  }
}

function usageWith(needsReauth: boolean, updatedAt: string): AccountUsageInfo {
  return {
    updated_at: updatedAt,
    five_hour: null,
    seven_day: null,
    seven_day_sonnet: null,
    grok_quota_snapshot_state: 'observed',
    needs_reauth: needsReauth
  }
}

const needsReauthLabel = 'admin.accounts.needsReauth'

describe('AccountUsageCell Grok needs-reauth persistence', () => {
  beforeEach(() => {
    getUsage.mockReset()
    queryQuota.mockReset()
    Object.defineProperty(window, 'matchMedia', {
      writable: true,
      value: vi.fn().mockImplementation(() => ({
        matches: true,
        media: '(min-width: 768px)',
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn()
      }))
    })
  })

  function mountCell(manualRefreshToken = 0) {
    return mount(AccountUsageCell, {
      props: {
        account: makeGrokAccount(),
        manualRefreshToken
      },
      global: {
        stubs: {
          GrokQuotaProbeCell: {
            props: ['showControls'],
            template: '<div data-test="probe-controls" :data-show="String(showControls)" />'
          }
        }
      }
    })
  }

  it('keeps the needs-reauth label and hidden probe controls across two refreshes', async () => {
    getUsage.mockResolvedValueOnce(usageWith(true, '2026-11-27T10:00:00Z'))
    const wrapper = mountCell(0)
    await flushPromises()

    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain(needsReauthLabel)
    expect(wrapper.get('[data-test="probe-controls"]').attributes('data-show')).toBe('false')

    // Second refresh cycle: the backend still reports needs_reauth, only the
    // snapshot timestamp moved. The label must survive the update.
    getUsage.mockResolvedValueOnce(usageWith(true, '2026-11-27T10:05:00Z'))
    await wrapper.setProps({ manualRefreshToken: 1 })
    await flushPromises()

    expect(getUsage).toHaveBeenCalledTimes(2)
    expect(wrapper.text()).toContain(needsReauthLabel)
    expect(wrapper.get('[data-test="probe-controls"]').attributes('data-show')).toBe('false')

    // A third pass without a backend recovery must not clear it either.
    getUsage.mockResolvedValueOnce(usageWith(true, '2026-11-27T10:10:00Z'))
    await wrapper.setProps({ manualRefreshToken: 2 })
    await flushPromises()

    expect(getUsage).toHaveBeenCalledTimes(3)
    expect(wrapper.text()).toContain(needsReauthLabel)
    expect(wrapper.get('[data-test="probe-controls"]').attributes('data-show')).toBe('false')
    wrapper.unmount()
  })

  it('only clears the needs-reauth state when the backend reports recovery', async () => {
    getUsage.mockResolvedValueOnce(usageWith(true, '2026-11-27T10:00:00Z'))
    const wrapper = mountCell(0)
    await flushPromises()
    expect(wrapper.text()).toContain(needsReauthLabel)

    // Re-authorization landed; the next usage read reports a healthy account.
    getUsage.mockResolvedValueOnce(usageWith(false, '2026-11-27T10:20:00Z'))
    await wrapper.setProps({ manualRefreshToken: 1 })
    await flushPromises()

    expect(wrapper.text()).not.toContain(needsReauthLabel)
    expect(wrapper.get('[data-test="probe-controls"]').attributes('data-show')).toBe('true')
    wrapper.unmount()
  })
})
