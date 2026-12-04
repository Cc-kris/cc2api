import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AccountUsageCell from '../AccountUsageCell.vue'
import ClaudeResetCreditsCell from '../ClaudeResetCreditsCell.vue'
import type { Account, AccountUsageInfo } from '@/types'

const { getUsage, getCredits } = vi.hoisted(() => ({
  getUsage: vi.fn(),
  getCredits: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { getUsage }
  }
}))

vi.mock('@/api/admin/claudeResetCredits', () => ({
  getClaudeResetCredits: getCredits,
  redeemClaudeResetCredit: vi.fn()
}))

// Keys pass through unchanged, so assertions match the i18n key the component requests.
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
      locale: { value: 'en' }
    })
  }
})

function makeAccount(overrides: Partial<Account>): Account {
  return {
    id: 1,
    name: 'claude',
    platform: 'anthropic',
    type: 'oauth',
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    status: 'active',
    error_message: null,
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: true,
    created_at: '2026-03-15T00:00:00Z',
    updated_at: '2026-03-15T00:00:00Z',
    schedulable: true,
    rate_limited_at: null,
    rate_limit_reset_at: null,
    overload_until: null,
    temp_unschedulable_until: null,
    temp_unschedulable_reason: null,
    session_window_start: null,
    session_window_end: null,
    session_window_status: null,
    ...overrides,
  }
}

const passiveUsage: AccountUsageInfo = {
  source: 'passive',
  updated_at: null,
  five_hour: { utilization: 10, resets_at: null, remaining_seconds: 0 },
  seven_day: null,
  seven_day_sonnet: null
} as unknown as AccountUsageInfo

const snapshot = { eligible: true, available_count: 1, credits: [], fetched_at: '2026-09-25T00:00:00Z' }

describe('AccountUsageCell Claude reset row', () => {
  beforeEach(() => {
    getUsage.mockReset()
    getCredits.mockReset()
    getCredits.mockResolvedValue(snapshot)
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
        dispatchEvent: vi.fn(),
      }))
    })
  })

  it('keeps the passive label and active-query button in the reset row for OAuth accounts', async () => {
    getUsage.mockResolvedValue(passiveUsage)
    const wrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ id: 11, type: 'oauth' }) }
    })
    await flushPromises()

    const resetRow = wrapper.findComponent(ClaudeResetCreditsCell)
    expect(resetRow.exists()).toBe(true)
    expect(resetRow.text()).toContain('admin.accounts.usageWindow.passiveSampled')
    expect(resetRow.text()).toContain('admin.accounts.usageWindow.activeQuery')
  })

  it('keeps the reset row slot for setup-token accounts but does not query reset credits', async () => {
    getUsage.mockResolvedValue({ ...passiveUsage, source: 'active' } as AccountUsageInfo)
    const wrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ id: 12, type: 'setup-token' }) }
    })
    await flushPromises()

    const resetRow = wrapper.findComponent(ClaudeResetCreditsCell)
    expect(resetRow.exists()).toBe(true)
    expect(resetRow.text()).toContain('admin.accounts.usageWindow.activeQuery')
    // The reset count is an OAuth-only control; a setup-token row must not query it.
    expect(resetRow.find('[data-testid="claude-reset-count"]').exists()).toBe(false)
    expect(getCredits).not.toHaveBeenCalled()
  })

  it('renders the reset row with a dash placeholder when no usage data exists', async () => {
    getUsage.mockResolvedValue(null)
    const wrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ id: 13, type: 'oauth' }) }
    })
    await flushPromises()

    const resetRow = wrapper.findComponent(ClaudeResetCreditsCell)
    expect(resetRow.exists()).toBe(true)
    const placeholder = resetRow.findAll('span').filter(s => s.classes('text-xs') && s.text() === '-')
    expect(placeholder).toHaveLength(1)
  })
})
