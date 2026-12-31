import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountStatusIndicator from '../AccountStatusIndicator.vue'
import type { Account } from '@/types'

const i18nParams: unknown[] = []
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: unknown) => {
        if (params) i18nParams.push(params)
        return key
      }
    })
  }
})

function makeAccount(overrides: Partial<Account>): Account {
  return {
    id: 1,
    name: 'account',
    platform: 'antigravity',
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

describe('AccountStatusIndicator', () => {
  it('Grok 账号在额度恢复前显示限流倒计时，过期后才显示独立的临时不可调度状态', async () => {
    const now = Date.now()
    const account = makeAccount({
      platform: 'grok',
      rate_limited_at: new Date(now - 60_000).toISOString(),
      rate_limit_reset_at: new Date(now + 60 * 60_000).toISOString(),
      temp_unschedulable_until: new Date(now + 2 * 60 * 60_000).toISOString(),
      temp_unschedulable_reason: 'synthetic scheduler rule'
    })
    const wrapper = mount(AccountStatusIndicator, {
      props: { account },
      global: { stubs: { Icon: true } }
    })

    expect(wrapper.get('.badge-warning').text()).toBe('admin.accounts.status.rateLimited')
    expect(wrapper.text()).toContain('admin.accounts.status.rateLimitedAutoResume')
    expect(wrapper.find('button').exists()).toBe(false)

    await wrapper.setProps({ account: { ...account, rate_limit_reset_at: account.rate_limited_at } })
    expect(wrapper.get('button').text()).toBe('admin.accounts.status.tempUnschedulable')
    expect(wrapper.text()).not.toContain('admin.accounts.status.rateLimitedAutoResume')
    wrapper.unmount()
  })

  it('Claude 5 系列模型限流时显示短别名', () => {
    const limited = { rate_limited_at: '2026-07-28T00:00:00Z', rate_limit_reset_at: '2099-07-28T00:00:00Z' }
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          extra: {
            model_rate_limits: {
              'claude-opus-5': limited,
              'claude-sonnet-5': limited,
              'claude-sonnet-5-5': limited,
              'claude-opus-5-5': limited,
              'claude-opus-4-8': limited,
              'claude-fable-5-1': limited,
              'claude-fable-5': limited
            }
          }
        })
      },
      global: { stubs: { Icon: true } }
    })

    const text = wrapper.text()
    for (const alias of ['COpus5', 'CSon5', 'CSon55', 'COpus55', 'COpus48', 'CFable51', 'CFable5']) {
      expect(text).toContain(alias)
    }
    expect(text).not.toContain('claude-sonnet-5')
    expect(text).not.toContain('claude-fable-5')
  })

  it('Gemini 3.6+ 与 4 Argon 模型限流时显示短别名', () => {
    const limited = { rate_limited_at: '2026-10-13T00:00:00Z', rate_limit_reset_at: '2099-10-13T00:00:00Z' }
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          extra: {
            model_rate_limits: {
              'gemini-3.6-flash': limited,
              'gemini-3.8-flash-high': limited,
              'gemini-4-argon-high': limited,
              'gemini-4-argon-low': limited
            }
          }
        })
      },
      global: { stubs: { Icon: true } }
    })

    const text = wrapper.text()
    for (const alias of ['G36F', 'G38FH', 'G4AH', 'G4AL']) {
      expect(text).toContain(alias)
    }
    expect(text).not.toContain('gemini-4-argon')
  })

  it('模型限流 + overages 启用 + 无 AICredits key → 显示 ⚡ (credits_active)', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 1,
          name: 'ag-1',
          extra: {
            allow_overages: true,
            model_rate_limits: {
              'claude-sonnet-4-5': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('⚡')
    expect(wrapper.text()).toContain('CSon45')
  })

  it('模型限流 + overages 未启用 → 普通限流样式（无 ⚡）', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 2,
          name: 'ag-2',
          extra: {
            model_rate_limits: {
              'claude-sonnet-4-5': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('CSon45')
    expect(wrapper.text()).not.toContain('⚡')
  })

  it('AICredits key 生效 → 显示积分已用尽 (credits_exhausted)', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 3,
          name: 'ag-3',
          extra: {
            allow_overages: true,
            model_rate_limits: {
              'AICredits': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    expect(wrapper.text()).toContain('admin.accounts.status.creditsExhausted')
  })

  it('模型限流 + overages 启用 + AICredits key 生效 → 普通限流样式（积分耗尽，无 ⚡）', () => {
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          id: 4,
          name: 'ag-4',
          extra: {
            allow_overages: true,
            model_rate_limits: {
              'claude-sonnet-4-5': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              },
              'AICredits': {
                rate_limited_at: '2026-03-15T00:00:00Z',
                rate_limit_reset_at: '2099-03-15T00:00:00Z'
              }
            }
          }
        })
      },
      global: {
        stubs: {
          Icon: true
        }
      }
    })

    // 模型限流 + 积分耗尽 → 不应显示 ⚡
    expect(wrapper.text()).toContain('CSon45')
    expect(wrapper.text()).not.toContain('⚡')
    // AICredits 积分耗尽状态应显示
    expect(wrapper.text()).toContain('admin.accounts.status.creditsExhausted')
  })

  it('模型限流恢复时间超过 24 小时时倒计时进位到天，提示框显示精确到分钟的完整日期', () => {
    i18nParams.length = 0
    const resetAt = new Date(Date.now() + 26 * 60 * 60 * 1000).toISOString()
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          extra: { model_rate_limits: { 'claude-opus-5': { rate_limited_at: new Date().toISOString(), rate_limit_reset_at: resetAt } } }
        })
      }
    })
    const resetText = i18nParams.map(params => (params as { time?: string }).time ?? '').join(' ')
    const expectedYear = String(new Date(resetAt).getFullYear())
    // formatDateTimeToMinute 输出含年份与分钟，不含秒。
    expect(resetText).toMatch(/\d{2}:\d{2}/)
    expect(resetText).toContain(expectedYear)
    expect(resetText).not.toMatch(/\d{2}:\d{2}:\d{2}/)
    // formatCountdown 对超过一天的间隔进位到天。
    expect(wrapper.text()).toContain('common.time.countdown.daysHours')
  })

  it('recalibrates rate limit state when tab becomes visible', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-03-17T00:00:00Z'))
    const hiddenSpy = vi.spyOn(document, 'hidden', 'get')
    hiddenSpy.mockReturnValue(false)
    const wrapper = mount(AccountStatusIndicator, {
      props: {
        account: makeAccount({
          rate_limited_at: '2026-03-16T23:55:00Z',
          rate_limit_reset_at: '2026-03-17T00:30:00Z'
        })
      },
      global: { stubs: { Icon: true } }
    })
    expect(wrapper.text()).toContain('admin.accounts.status.rateLimited')

    hiddenSpy.mockReturnValue(true)
    document.dispatchEvent(new Event('visibilitychange'))
    vi.setSystemTime(new Date('2026-03-17T01:00:00Z'))
    hiddenSpy.mockReturnValue(false)
    document.dispatchEvent(new Event('visibilitychange'))
    await wrapper.vm.$nextTick()
    expect(wrapper.text()).not.toContain('admin.accounts.status.rateLimited')
    hiddenSpy.mockRestore()
    wrapper.unmount()
    vi.useRealTimers()
  })
})
