import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { getCurrentInstance, shallowRef } from 'vue'
import { createI18n } from 'vue-i18n'
import AccountUsageCell from '../AccountUsageCell.vue'
import OpenAIQuotaResetCell from '../OpenAIQuotaResetCell.vue'
import UsageProgressBar from '../UsageProgressBar.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { GrokQuotaProbeResult } from '@/api/admin/grok'
import type { Account, AccountUsageInfo } from '@/types'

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
    // Keep key-based assertions for fixtures without an explicit locale plugin.
    useI18n: () => getCurrentInstance()?.appContext.config.globalProperties.$i18n
      ? actual.useI18n()
      : { t: (key: string, params?: { result?: string }) => params?.result ? `${key}: ${params.result}` : key }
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

const manualQuotaResult: GrokQuotaProbeResult = {
  source: 'active_probe',
  status_code: 200,
  snapshot: {
    requests: { limit: 100, remaining: 71 },
    entitlement_status: 'active',
    status_code: 200,
    headers_observed: true,
    updated_at: '2026-11-19T00:00:00Z'
  },
  headers_observed: true,
  reset_supported: false,
  fetched_at: 1
}
const probeButton = 'button[title="admin.accounts.usageWindow.grokProbeTooltip"]'
const observedUsage: AccountUsageInfo = {
  updated_at: null,
  five_hour: null,
  seven_day: null,
  seven_day_sonnet: null,
  grok_quota_snapshot_state: 'observed'
}

describe('AccountUsageCell', () => {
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
        dispatchEvent: vi.fn(),
      }))
    })
  })

  it('discards usage from a previous lite row without clearing the current request loading state (V09-T35)', async () => {
    let resolveOld!: (usage: AccountUsageInfo) => void
    let resolveNew!: (usage: AccountUsageInfo) => void
    getUsage.mockReturnValueOnce(new Promise<AccountUsageInfo>(resolve => { resolveOld = resolve }))
      .mockReturnValueOnce(new Promise<AccountUsageInfo>(resolve => { resolveNew = resolve }))
    const wrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ id: 3501, platform: 'openai', extra: {} }) },
      global: { stubs: { UsageProgressBar: true } }
    })
    await flushPromises()
    await wrapper.setProps({ account: makeAccount({ id: 3502, platform: 'openai', extra: {} }) })
    await flushPromises()
    expect(getUsage.mock.calls.map(([id]) => id)).toEqual([3501, 3502])
    resolveOld({ five_hour: { utilization: 99, resets_at: null } })
    await flushPromises()
    expect(wrapper.findAll('usage-progress-bar-stub')).toHaveLength(0)
    resolveNew({ five_hour: { utilization: 25, resets_at: null } })
    await flushPromises()
    expect(wrapper.get('usage-progress-bar-stub').attributes('utilization')).toBe('25')
    wrapper.unmount()
  })

  it('keeps fresh usage after an older refresh-key response arrives for the same lite row (V09-T35)', async () => {
    let resolveOld!: (usage: AccountUsageInfo) => void
    getUsage.mockReturnValueOnce(new Promise<AccountUsageInfo>(resolve => { resolveOld = resolve }))
      .mockResolvedValueOnce({ five_hour: { utilization: 30, resets_at: null } })
    const row = makeAccount({ id: 3503, platform: 'openai', extra: { codex_5h_used_percent: 10 } })
    const wrapper = mount(AccountUsageCell, {
      props: { account: row }, global: { stubs: { UsageProgressBar: true } }
    })
    await flushPromises()
    await wrapper.setProps({ account: { ...row, extra: { codex_5h_used_percent: 30 } } })
    await flushPromises()
    expect(wrapper.get('usage-progress-bar-stub').attributes('utilization')).toBe('30')
    resolveOld({ five_hour: { utilization: 99, resets_at: null } })
    await flushPromises()
    expect(wrapper.get('usage-progress-bar-stub').attributes('utilization')).toBe('30')
    wrapper.unmount()
  })

  it('renders Grok billing, local usage and native quota snapshots', async () => {
    getUsage.mockResolvedValue({
      subscription_tier: 'SuperGrok',
      grok_entitlement_status: 'active',
      grok_billing: {
        plan: 'SuperGrok',
        period_type: 'weekly',
        usage_percent: 35,
        period_end: '2026-07-31T00:00:00Z'
      },
      grok_local_usage_7d: {
        requests: 7,
        tokens: 12345,
        cost: 1.25,
        standard_cost: 1.25,
        user_cost: 1.5
      },
      grok_request_quota: {
        limit: 100,
        remaining: 80,
        reset_at: '2026-07-25T00:00:00Z'
      },
      grok_token_quota: {
        limit: 100000,
        remaining: 75000,
        reset_at: '2026-07-25T00:00:00Z'
      },
      grok_quota_snapshot_state: 'observed',
      grok_last_status_code: 200
    })

    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 4501,
          platform: 'grok',
          type: 'oauth'
        })
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt'],
            template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ resetsAt }}</div>'
          },
          AccountQuotaInfo: true,
          GrokQuotaProbeCell: {
            template: '<div data-test="grok-probe" />'
          }
        }
      }
    })

    await flushPromises()

    expect(getUsage).toHaveBeenCalledWith(4501)
    expect(wrapper.text()).toContain('active')
    expect(wrapper.text()).toContain('7 req')
    expect(wrapper.text()).toContain('12.3K')
    expect(wrapper.text()).toContain('A $1.25')
    expect(wrapper.text()).toContain('U $1.50')
    expect(wrapper.text()).toContain('7d|35|2026-07-31T00:00:00Z')
    expect(wrapper.find('[data-test="grok-probe"]').exists()).toBe(true)
  })

  it.each([
    ['en', 'Estimated from local token usage over the rolling 24-hour window (500.0K limit)'],
    ['zh', '按 sub2api 近 24 小时本地 Token 用量估算（上限 500.0K）']
  ] as const)('shows Free Grok rolling usage rather than native or weekly quotas in %s', async (locale, title) => {
    const usage: AccountUsageInfo = {
      ...observedUsage,
      subscription_tier: 'Free',
      grok_free_token_limit: 500_000,
      grok_local_usage_24h: { requests: 3, tokens: 475_000, cost: 0, standard_cost: 0 },
      grok_local_usage_7d: { requests: 99, tokens: 990_000, cost: 0, standard_cost: 0 },
      grok_request_quota: { limit: 100, remaining: 20 },
      grok_token_quota: { limit: 2_000_000, remaining: 1_500_000 }
    }
    const i18n = createI18n({ legacy: false, locale, fallbackLocale: false, messages: { en, zh } })
    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({ id: 4542, platform: 'grok' }),
        desktopBatch: { read: () => ({ data: usage, pending: false, failed: false }), beginRowUpdate: vi.fn() }
      },
      global: { plugins: [i18n], stubs: { GrokQuotaProbeCell: true } }
    })
    try {
      await flushPromises()
      const bars = wrapper.findAllComponents(UsageProgressBar)
      expect(bars.map(bar => [bar.props('label'), bar.props('utilization')])).toEqual([['24h', 95]])
      expect(bars[0].attributes('title')).toBe(title)
      expect(wrapper.text()).toContain('3 req')
      expect(wrapper.text()).toContain('475.0K')
      expect(wrapper.text()).not.toContain('99 req')
    } finally {
      wrapper.unmount()
    }
  })

  it.each([
    ['en', 'Grok request quota remaining', 'Grok token quota remaining'],
    ['zh', 'Grok 剩余请求配额', 'Grok 剩余 Token 配额']
  ] as const)('renders localized Grok meters with clamped values and independent resets in %s', async (locale, requestLabel, tokenLabel) => {
    const usage: AccountUsageInfo = {
      ...observedUsage,
      subscription_tier: 'SuperGrok',
      grok_request_quota: { limit: 100, remaining: 110, reset_at: '2026-11-20T00:01:00Z' },
      grok_token_quota: { limit: 1000, remaining: -1, reset_at: '2026-11-20T00:03:00Z' }
    }
    const i18n = createI18n({ legacy: false, globalInjection: true, locale, fallbackLocale: false, messages: { en, zh } })
    const beginRowUpdate = vi.fn()
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-11-20T00:00:00Z'))
    try {
      const wrapper = mount(AccountUsageCell, {
        props: {
          account: makeAccount({ id: 4541, platform: 'grok' }),
          desktopBatch: { read: () => ({ data: usage, pending: false, failed: false }), beginRowUpdate }
        },
        global: { plugins: [i18n], stubs: { GrokQuotaProbeCell: true } }
      })
      try {
        const bars = wrapper.findAllComponents(UsageProgressBar)
        expect(bars).toHaveLength(2)
        const [requests, tokens] = bars
        const meters = bars.map(bar => bar.get('[role="meter"]'))
        expect(meters.map(meter => [meter.attributes('aria-label'), meter.attributes('aria-valuetext')])).toEqual([
          [requestLabel, '100%'],
          [tokenLabel, '0%']
        ])
        expect(meters[0].get('div').classes()).toContain('bg-green-700')
        expect(meters[1].get('div').classes()).toContain('bg-red-700')
        const resetNowLabel = locale === 'zh' ? '现在' : 'Now'
        expect(requests.text()).toContain('1m')
        expect(tokens.text()).toContain('3m')
        expect(tokens.text()).not.toContain(resetNowLabel)

        // The request reset has arrived, but the empty token meter still has time left.
        await vi.advanceTimersByTimeAsync(60_000)
        expect(requests.text()).toContain(resetNowLabel)
        expect(tokens.text()).toContain('2m')
        expect(tokens.text()).not.toContain(resetNowLabel)
        expect(getUsage).not.toHaveBeenCalled()
        expect(queryQuota).not.toHaveBeenCalled()
        expect(beginRowUpdate).not.toHaveBeenCalled()
      } finally {
        wrapper.unmount()
      }
    } finally {
      vi.useRealTimers()
    }
  })

  it.each([
    { forbidden_type: 'validation', needs_verify: true, validation_url: 'https://example.test/verify' },
    { forbidden_type: 'violation', is_banned: true }
  ])('keeps a $forbidden_type blocker received during a manual Grok probe', async (flags) => {
    const probe = Promise.withResolvers<GrokQuotaProbeResult>()
    queryQuota.mockReturnValue(probe.promise)
    const account = makeAccount({ id: 4502, platform: 'grok', schedulable: false })
    const usage = shallowRef(observedUsage)
    const blocked: AccountUsageInfo = {
      ...observedUsage,
      ...flags,
      is_forbidden: true,
      grok_entitlement_status: 'forbidden',
      grok_last_status_code: 403,
      error: 'Persisted denial',
      error_code: 'forbidden'
    }
    const beginRowUpdate = vi.fn()
    const wrapper = mount(AccountUsageCell, {
      props: {
        account,
        desktopBatch: { read: () => ({ data: usage.value, pending: false, failed: false }), beginRowUpdate }
      }
    })

    await wrapper.get(probeButton).trigger('click')
    usage.value = blocked
    await flushPromises()
    expect(wrapper.text()).toContain('forbidden')
    expect(wrapper.find(probeButton).exists()).toBe(false)

    probe.resolve(manualQuotaResult)
    await flushPromises()
    expect(queryQuota.mock.calls).toEqual([[account.id]])
    expect(wrapper.text()).toContain('forbidden')
    expect(wrapper.text()).toContain('grokProbeResult: admin.accounts.usageWindow.grokRequests 71/100 | active')
    expect(beginRowUpdate).not.toHaveBeenCalled()
    expect(getUsage).not.toHaveBeenCalled()
    expect(account.schedulable).toBe(false)
    expect(usage.value).toEqual(blocked)
    wrapper.unmount()
  })

  it('keeps the single-row usage error when a Grok manual probe succeeds', async () => {
    getUsage.mockResolvedValue({ ...observedUsage, error: 'Persisted usage error', error_code: 'rate_limited' })
    queryQuota.mockResolvedValue(manualQuotaResult)
    const wrapper = mount(AccountUsageCell, { props: { account: makeAccount({ id: 4503, platform: 'grok' }) } })
    await flushPromises()

    await wrapper.get(probeButton).trigger('click')
    await flushPromises()

    expect(wrapper.get('[title="Persisted usage error"]').text()).toBe('admin.accounts.rateLimited')
    expect(wrapper.text()).toContain('71/100')
    expect(getUsage).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('does not supersede a failed desktop usage read with a manual Grok result', async () => {
    queryQuota.mockResolvedValue(manualQuotaResult)
    const beginRowUpdate = vi.fn()
    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({ id: 4504, platform: 'grok' }),
        desktopBatch: { read: () => ({ data: null, pending: false, failed: true }), beginRowUpdate }
      }
    })

    await wrapper.get(probeButton).trigger('click')
    await flushPromises()

    expect(wrapper.text()).toContain('common.error')
    expect(wrapper.text()).toContain('71/100')
    expect(beginRowUpdate).not.toHaveBeenCalled()
    expect(getUsage).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it.each([
    ['anthropic', 'oauth'],
    ['anthropic', 'setup-token'],
    ['openai', 'oauth']
  ] as const)('keeps %s %s values mounted and disables queries during a refresh', async (platform, type) => {
    let finish!: (data: unknown) => void
    getUsage.mockResolvedValueOnce({ five_hour: { utilization: 21, resets_at: null } })
      .mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const resetCell = { template: '<div><slot name="pre-actions" /></div>' }
    const wrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ id: 3802, platform, type }) },
      global: { stubs: { ClaudeResetCreditsCell: resetCell, OpenAIQuotaResetCell: resetCell } }
    })
    await flushPromises()
    const bar = wrapper.getComponent(UsageProgressBar).element
    const button = wrapper.get('button')
    await wrapper.setProps({ manualRefreshToken: 1 })
    await flushPromises()
    expect(wrapper.getComponent(UsageProgressBar).element).toBe(bar)
    expect(wrapper.text()).toContain('21%')
    expect(wrapper.find('.animate-pulse').exists()).toBe(false)
    expect(wrapper.attributes('aria-busy')).toBe('true')
    expect(button.attributes('disabled')).toBeDefined()
    expect(button.get('svg').classes()).toContain('animate-spin')
    finish({ five_hour: { utilization: 44, resets_at: null } })
    await flushPromises()
    expect(wrapper.getComponent(UsageProgressBar).element).toBe(bar)
    expect(wrapper.text()).toContain('44%')
    expect(wrapper.attributes('aria-busy')).toBe('false')
    expect(button.attributes('disabled')).toBeUndefined()
    expect(button.get('svg').classes()).not.toContain('animate-spin')
    wrapper.unmount()
  })

  it('Antigravity 图片用量会聚合新旧 image 模型', async () => {
    getUsage.mockResolvedValue({
      antigravity_quota: {
        'gemini-2.5-flash-image': {
          utilization: 45,
          reset_time: '2026-03-01T11:00:00Z'
        },
        'gemini-3.1-flash-image': {
          utilization: 20,
          reset_time: '2026-03-01T10:00:00Z'
        },
        'gemini-3-pro-image': {
          utilization: 70,
          reset_time: '2026-03-01T09:00:00Z'
        }
      }
    })

    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 1001,
          platform: 'antigravity',
          type: 'oauth',
          extra: {}
        })
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'color'],
            template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ resetsAt }}</div>'
          },
          AccountQuotaInfo: true
        }
      }
    })

    await flushPromises()

    expect(wrapper.text()).toContain('admin.accounts.usageWindow.gemini3Image|70|2026-03-01T09:00:00Z')
  })

  it('Antigravity 会显示 AI Credits 余额信息', async () => {
    getUsage.mockResolvedValue({
      ai_credits: [
        {
          credit_type: 'GOOGLE_ONE_AI',
          amount: 25,
          minimum_balance: 5
        }
      ]
    })

    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 1002,
          platform: 'antigravity',
          type: 'oauth',
          extra: {}
        })
      },
      global: {
        stubs: {
          UsageProgressBar: true,
          AccountQuotaInfo: true
        }
      }
    })

    await flushPromises()

    expect(wrapper.text()).toContain('admin.accounts.aiCreditsBalance')
    expect(wrapper.text()).toContain('25')
  })


  it('OpenAI OAuth 快照已过期时首屏会重新请求 usage', async () => {
    getUsage.mockResolvedValue({
      five_hour: {
        utilization: 15,
        resets_at: '2026-03-08T12:00:00Z',
        remaining_seconds: 3600,
        window_stats: {
          requests: 3,
          tokens: 300,
          cost: 0.03,
          standard_cost: 0.03,
          user_cost: 0.03
        }
      },
      seven_day: {
        utilization: 77,
        resets_at: '2026-03-13T12:00:00Z',
        remaining_seconds: 3600,
        window_stats: {
          requests: 3,
          tokens: 300,
          cost: 0.03,
          standard_cost: 0.03,
          user_cost: 0.03
        }
      }
    })

    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 2000,
          platform: 'openai',
          type: 'oauth',
          extra: {
            codex_usage_updated_at: '2026-03-07T00:00:00Z',
            codex_5h_used_percent: 12,
            codex_5h_reset_at: '2026-03-08T12:00:00Z',
            codex_7d_used_percent: 34,
            codex_7d_reset_at: '2026-03-13T12:00:00Z'
          }
        })
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
            template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ windowStats?.tokens }}</div>'
          },
          AccountQuotaInfo: true
        }
      }
    })

    await flushPromises()

    expect(getUsage).toHaveBeenCalledWith(2000)
    expect(wrapper.text()).toContain('5h|15|300')
    expect(wrapper.text()).toContain('7d|77|300')
  })

  it('OpenAI OAuth 有 codex 快照时仍然使用 /usage API 数据渲染', async () => {
    getUsage.mockResolvedValue({
      five_hour: {
        utilization: 18,
        resets_at: '2099-03-07T12:00:00Z',
        remaining_seconds: 3600,
        window_stats: {
          requests: 9,
          tokens: 900,
          cost: 0.09,
          standard_cost: 0.09,
          user_cost: 0.09
        }
      },
      seven_day: {
        utilization: 36,
        resets_at: '2099-03-13T12:00:00Z',
        remaining_seconds: 3600,
        window_stats: {
          requests: 9,
          tokens: 900,
          cost: 0.09,
          standard_cost: 0.09,
          user_cost: 0.09
        }
      }
    })

    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 2001,
          platform: 'openai',
          type: 'oauth',
          extra: {
            codex_usage_updated_at: '2099-03-07T10:00:00Z',
            codex_5h_used_percent: 12,
            codex_5h_reset_at: '2099-03-07T12:00:00Z',
            codex_7d_used_percent: 34,
            codex_7d_reset_at: '2099-03-13T12:00:00Z'
          }
        })
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
            template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ windowStats?.tokens }}</div>'
          },
          AccountQuotaInfo: true
        }
      }
    })

    await flushPromises()

    expect(getUsage).toHaveBeenCalledWith(2001)
    // 单一数据源：始终使用 /usage API 返回值，忽略 codex 快照
    expect(wrapper.text()).toContain('5h|18|900')
    expect(wrapper.text()).toContain('7d|36|900')
  })

  it('OpenAI OAuth 有现成快照时，手动刷新信号会触发 usage 重拉', async () => {
    getUsage.mockResolvedValue({
      five_hour: {
        utilization: 18,
        resets_at: '2099-03-07T12:00:00Z',
        remaining_seconds: 3600,
        window_stats: {
          requests: 9,
          tokens: 900,
          cost: 0.09,
          standard_cost: 0.09,
          user_cost: 0.09
        }
      },
      seven_day: {
        utilization: 36,
        resets_at: '2099-03-13T12:00:00Z',
        remaining_seconds: 3600,
        window_stats: {
          requests: 9,
          tokens: 900,
          cost: 0.09,
          standard_cost: 0.09,
          user_cost: 0.09
        }
      }
    })

    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 2010,
          platform: 'openai',
          type: 'oauth',
          extra: {
            codex_usage_updated_at: '2099-03-07T10:00:00Z',
            codex_5h_used_percent: 12,
            codex_5h_reset_at: '2099-03-07T12:00:00Z',
            codex_7d_used_percent: 34,
            codex_7d_reset_at: '2099-03-13T12:00:00Z'
          },
          rate_limit_reset_at: null
        }),
        manualRefreshToken: 0
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
            template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ windowStats?.tokens }}</div>'
          },
          AccountQuotaInfo: true
        }
      }
    })

    await flushPromises()
    // mount 时已经拉取一次
    expect(getUsage).toHaveBeenCalledTimes(1)

    await wrapper.setProps({ manualRefreshToken: 1 })
    await flushPromises()

    // 手动刷新再拉一次
    expect(getUsage).toHaveBeenCalledTimes(2)
    expect(getUsage).toHaveBeenCalledWith(2010)
    // 单一数据源：始终使用 /usage API 值
    expect(wrapper.text()).toContain('5h|18|900')
  })

  it('OpenAI OAuth 在无 codex 快照时会回退显示 usage 接口窗口', async () => {
	getUsage.mockResolvedValue({
	  five_hour: {
	    utilization: 0,
	    resets_at: null,
	    remaining_seconds: 0,
	    window_stats: {
	      requests: 2,
	      tokens: 27700,
	      cost: 0.06,
	      standard_cost: 0.06,
	      user_cost: 0.06
	    }
	  },
	  seven_day: {
	    utilization: 0,
	    resets_at: null,
	    remaining_seconds: 0,
	    window_stats: {
	      requests: 2,
	      tokens: 27700,
	      cost: 0.06,
	      standard_cost: 0.06,
	      user_cost: 0.06
	    }
	  }
	})

		const wrapper = mount(AccountUsageCell, {
		  props: {
		    account: makeAccount({
		      id: 2002,
		      platform: 'openai',
		      type: 'oauth',
		      extra: {}
		    })
		  },
	  global: {
	    stubs: {
	      UsageProgressBar: {
	        props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
	        template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ windowStats?.tokens }}</div>'
	      },
	      AccountQuotaInfo: true
	    }
	  }
	})

	await flushPromises()

	expect(getUsage).toHaveBeenCalledWith(2002)
	expect(wrapper.text()).toContain('5h|0|27700')
	expect(wrapper.text()).toContain('7d|0|27700')
  })

  it('OpenAI OAuth 在行数据刷新但仍无 codex 快照时会重新拉取 usage', async () => {
	getUsage
	  .mockResolvedValueOnce({
	    five_hour: {
	      utilization: 0,
	      resets_at: null,
	      remaining_seconds: 0,
	      window_stats: {
	        requests: 1,
	        tokens: 100,
	        cost: 0.01,
	        standard_cost: 0.01,
	        user_cost: 0.01
	      }
	    },
	    seven_day: null
	  })
	  .mockResolvedValueOnce({
	    five_hour: {
	      utilization: 0,
	      resets_at: null,
	      remaining_seconds: 0,
	      window_stats: {
	        requests: 2,
	        tokens: 200,
	        cost: 0.02,
	        standard_cost: 0.02,
	        user_cost: 0.02
	      }
	    },
	    seven_day: null
	  })

		const wrapper = mount(AccountUsageCell, {
		  props: {
		    account: makeAccount({
		      id: 2003,
		      platform: 'openai',
		      type: 'oauth',
		      updated_at: '2026-03-07T10:00:00Z',
		      extra: {}
		    })
		  },
	  global: {
	    stubs: {
	      UsageProgressBar: {
	        props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
	        template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ windowStats?.tokens }}</div>'
	      },
	      AccountQuotaInfo: true
	    }
	  }
	})

	await flushPromises()
	expect(wrapper.text()).toContain('5h|0|100')
	expect(getUsage).toHaveBeenCalledTimes(1)

	await wrapper.setProps({
	  account: {
	    id: 2003,
	    platform: 'openai',
	    type: 'oauth',
	    updated_at: '2026-03-07T10:01:00Z',
	    extra: {}
	  }
	})

	await flushPromises()
	expect(getUsage).toHaveBeenCalledTimes(2)
	expect(wrapper.text()).toContain('5h|0|200')
  })

  it('OpenAI OAuth 已限额时显示 /usage API 返回的限额数据', async () => {
	getUsage.mockResolvedValue({
	  five_hour: {
	    utilization: 100,
	    resets_at: '2026-03-07T12:00:00Z',
	    remaining_seconds: 3600,
	    window_stats: {
	      requests: 211,
	      tokens: 106540000,
	      cost: 38.13,
	      standard_cost: 38.13,
	      user_cost: 38.13
	    }
	  },
	  seven_day: {
	    utilization: 100,
	    resets_at: '2026-03-13T12:00:00Z',
	    remaining_seconds: 3600,
	    window_stats: {
	      requests: 211,
	      tokens: 106540000,
	      cost: 38.13,
	      standard_cost: 38.13,
	      user_cost: 38.13
	    }
	  }
	})

		const wrapper = mount(AccountUsageCell, {
		  props: {
		    account: makeAccount({
		      id: 2004,
		      platform: 'openai',
		      type: 'oauth',
		      rate_limit_reset_at: '2099-03-07T12:00:00Z',
		      extra: {
		        codex_5h_used_percent: 0,
		        codex_7d_used_percent: 0
		      }
		    })
		  },
	  global: {
	    stubs: {
	      UsageProgressBar: {
	        props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
	        template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ windowStats?.tokens }}</div>'
	      },
	      AccountQuotaInfo: true
	    }
	  }
	})

	await flushPromises()

  expect(getUsage).toHaveBeenCalledWith(2004)
  expect(wrapper.text()).toContain('5h|100|106540000')
  expect(wrapper.text()).toContain('7d|100|106540000')
  })

  it('Key 账号会展示 today stats 徽章并带 A/U 提示', async () => {
		const wrapper = mount(AccountUsageCell, {
		  props: {
		    account: makeAccount({
		      id: 3001,
		      platform: 'anthropic',
		      type: 'apikey'
		    }),
		    todayStats: {
		      requests: 1_000_000,
		      tokens: 1_000_000_000,
		      cost: 12.345,
		      standard_cost: 12.345,
		      user_cost: 6.789
		    }
		  },
		  global: {
		    stubs: {
		      UsageProgressBar: true,
		      AccountQuotaInfo: true
		    }
		  }
		})

		await flushPromises()

		expect(wrapper.text()).toContain('1.0M req')
		expect(wrapper.text()).toContain('1.0B')
		expect(wrapper.text()).toContain('A $12.35')
		expect(wrapper.text()).toContain('U $6.79')

		const badges = wrapper.findAll('span[title]')
		expect(badges.some(node => node.attributes('title') === 'usage.accountBilled')).toBe(true)
		expect(badges.some(node => node.attributes('title') === 'usage.userBilled')).toBe(true)
  })

  it('Key 账号在 today stats loading 时显示骨架屏', async () => {
		const wrapper = mount(AccountUsageCell, {
		  props: {
		    account: makeAccount({
		      id: 3002,
		      platform: 'anthropic',
		      type: 'apikey'
		    }),
		    todayStats: null,
		    todayStatsLoading: true
		  },
		  global: {
		    stubs: {
		      UsageProgressBar: true,
		      AccountQuotaInfo: true
		    }
		  }
		})

		await flushPromises()

		expect(wrapper.findAll('.animate-pulse').length).toBeGreaterThan(0)
  })

  it('Key 账号在无 today stats 且无配额时显示兜底短横线', async () => {
		const wrapper = mount(AccountUsageCell, {
		  props: {
		    account: makeAccount({
		      id: 3003,
		      platform: 'anthropic',
		      type: 'apikey',
		      quota_limit: 0,
		      quota_daily_limit: 0,
		      quota_weekly_limit: 0
		    }),
		    todayStats: null,
		    todayStatsLoading: false
		  },
		  global: {
		    stubs: {
		      UsageProgressBar: true,
		      AccountQuotaInfo: true
		    }
		  }
		})

		await flushPromises()

		expect(wrapper.text().trim()).toBe('-')
  })

  it('Vertex 账号会在 Gemini 用量窗口里展示 today stats 徽章', async () => {
		const wrapper = mount(AccountUsageCell, {
		  props: {
		    account: makeAccount({
		      id: 4001,
		      platform: 'gemini',
		      type: 'service_account',
          credentials: {
            tier_id: 'vertex',
            project_id: 'vertex-proj',
            client_email: 'svc@vertex-proj.iam.gserviceaccount.com',
            location: 'global'
          },
		      extra: {}
		    }),
		    todayStats: {
		      requests: 0,
		      tokens: 0,
		      cost: 0,
		      standard_cost: 0,
		      user_cost: 0
		    }
		  },
		  global: {
		    stubs: {
		      UsageProgressBar: true,
		      AccountQuotaInfo: true
		    }
		  }
		})

		await flushPromises()

		expect(wrapper.text()).toContain('0 req')
		expect(wrapper.text()).toContain('0')
		expect(wrapper.text()).toContain('A $0.00')
		expect(wrapper.text()).toContain('U $0.00')
  })

  it('Vertex 账号不设上限时不显示配额进度条', async () => {
    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 4011,
          platform: 'gemini',
          type: 'service_account',
          credentials: { tier_id: 'vertex', project_id: 'vertex-proj', location: 'global' },
          extra: {}
        }),
        todayStats: {
          requests: 3,
          tokens: 1200,
          cost: 0.42,
          standard_cost: 0.42,
          user_cost: 0.5
        }
      },
      global: {
        stubs: {
          UsageProgressBar: true,
          AccountQuotaInfo: true
        }
      }
    })

    await flushPromises()

    expect(wrapper.text()).toContain('A $0.42')
    expect(wrapper.findAll('usage-progress-bar-stub')).toHaveLength(0)
    expect(getUsage).not.toHaveBeenCalled()
  })

  it('Vertex 账号设置了配额上限时显示配额进度条', async () => {
    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 4012,
          platform: 'gemini',
          type: 'service_account',
          credentials: { tier_id: 'vertex', project_id: 'vertex-proj', location: 'global' },
          extra: { quota_daily_start: new Date().toISOString() },
          quota_used: 123.456,
          quota_limit: 500,
          quota_daily_limit: 50,
          quota_daily_used: 12.5
        }),
        todayStats: null,
        todayStatsLoading: false
      },
      global: {
        stubs: {
          UsageProgressBar: true,
          AccountQuotaInfo: true
        }
      }
    })

    await flushPromises()

    const bars = wrapper.findAll('usage-progress-bar-stub')
    expect(bars.map((bar) => bar.attributes('label'))).toEqual(['1d', 'total'])
    expect(getUsage).not.toHaveBeenCalled()
  })

  it('hides native Grok request/token bars when weekly billing is present and falls back to monthly local usage', async () => {
    const usage: AccountUsageInfo = {
      ...observedUsage,
      subscription_tier: 'SuperGrok',
      grok_billing: {
        plan: 'SuperGrok',
        period_type: 'weekly',
        usage_percent: 62,
        period_end: '2026-11-30T00:00:00Z'
      },
      grok_request_quota: { limit: 100, remaining: 50, reset_at: '2026-11-24T00:00:00Z' },
      grok_token_quota: { limit: 10000, remaining: 4000, reset_at: '2026-11-24T00:00:00Z' },
      grok_local_usage_monthly: { requests: 14, tokens: 8200, cost: 3.4, standard_cost: 3.4 }
    }
    const wrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({ id: 4550, platform: 'grok', type: 'oauth' }),
        desktopBatch: { read: () => ({ data: usage, pending: false, failed: false }), beginRowUpdate: vi.fn() }
      },
      global: {
        stubs: {
          UsageProgressBar: {
            props: ['label', 'utilization'],
            template: '<div class="usage-bar">{{ label }}|{{ utilization }}</div>'
          },
          GrokQuotaProbeCell: true
        }
      }
    })
    await flushPromises()
    const bars = wrapper.findAll('.usage-bar').map(node => node.text())
    expect(bars).toEqual(['7d|62'])
    expect(wrapper.text()).toContain('14 req')
    expect(wrapper.text()).toContain('8.2K')
    expect(wrapper.text()).toContain('A $3.40')
    wrapper.unmount()
  })

  it('renders Grok no_headers/unknown states, retry-after rounding, and hides probe controls on needs_reauth', async () => {
    const baseAccount = makeAccount({ id: 4551, platform: 'grok', type: 'oauth' })
    const mountWithUsage = (usage: AccountUsageInfo) => mount(AccountUsageCell, {
      props: {
        account: baseAccount,
        desktopBatch: { read: () => ({ data: usage, pending: false, failed: false }), beginRowUpdate: vi.fn() }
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

    const noHeaders = mountWithUsage({
      ...observedUsage,
      grok_quota_snapshot_state: 'no_headers',
      grok_retry_after_seconds: 61
    })
    await flushPromises()
    expect(noHeaders.text()).toContain('admin.accounts.usageWindow.grokNoHeaders')
    expect(noHeaders.text()).toContain('admin.accounts.usageWindow.grokRetryAfter')
    expect(noHeaders.get('[data-test="probe-controls"]').attributes('data-show')).toBe('true')
    noHeaders.unmount()

    const unknownState = mountWithUsage({
      ...observedUsage,
      grok_quota_snapshot_state: 'unknown',
      grok_retry_after_seconds: 0
    })
    await flushPromises()
    expect(unknownState.text()).toContain('admin.accounts.usageWindow.grokUnknown')
    expect(unknownState.text()).not.toContain('admin.accounts.usageWindow.grokRetryAfter')
    unknownState.unmount()

    const reauth = mountWithUsage({
      ...observedUsage,
      needs_reauth: true
    })
    await flushPromises()
    expect(reauth.text()).toContain('admin.accounts.needsReauth')
    expect(reauth.get('[data-test="probe-controls"]').attributes('data-show')).toBe('false')
    reauth.unmount()
  })

  it('OpenAI 重置成功后 5 秒内不重复拉取 usage，窗口结束后恢复', async () => {
    getUsage.mockResolvedValue({
      five_hour: {
        utilization: 18,
        resets_at: '2099-03-07T12:00:00Z',
        remaining_seconds: 3600,
        window_stats: { requests: 9, tokens: 900, cost: 0.09, standard_cost: 0.09, user_cost: 0.09 }
      },
      seven_day: null
    })

    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-03-07T10:00:00Z'))
    try {
      const baseAccount = makeAccount({
        id: 2030,
        platform: 'openai',
        type: 'oauth',
        updated_at: '2026-03-07T10:00:00Z',
        extra: {}
      })
      const wrapper = mount(AccountUsageCell, {
        props: { account: baseAccount },
        global: {
          stubs: {
            UsageProgressBar: {
              props: ['label', 'utilization', 'resetsAt', 'windowStats', 'color'],
              template: '<div class="usage-bar">{{ label }}|{{ utilization }}|{{ windowStats?.tokens }}</div>'
            },
            AccountQuotaInfo: true
          }
        }
      })

      await flushPromises()
      expect(getUsage).toHaveBeenCalledTimes(1)
      const resetCell = wrapper.findComponent(OpenAIQuotaResetCell)
      expect(resetCell.exists()).toBe(true)

      // The reset response already carries the fresh account; its updated_at
      // change must not trigger a second usage fetch inside the 5s window.
      resetCell.vm.$emit('account-updated', { ...baseAccount, updated_at: '2026-03-07T10:00:01Z' })
      await flushPromises()

      await wrapper.setProps({ account: { ...baseAccount, updated_at: '2026-03-07T10:00:03Z' } })
      await flushPromises()
      expect(getUsage).toHaveBeenCalledTimes(1)

      // The window is time-based, not a latch: an emitted update that never
      // produces a handled prop change must not suppress future refreshes
      // forever. Once the window has elapsed a later update refreshes again.
      resetCell.vm.$emit('account-updated', { ...baseAccount, updated_at: '2026-03-07T10:00:04Z' })
      await flushPromises()
      vi.advanceTimersByTime(5_001)
      await wrapper.setProps({ account: { ...baseAccount, updated_at: '2026-03-07T10:00:10Z' } })
      await flushPromises()

      expect(getUsage).toHaveBeenCalledTimes(2)
      wrapper.unmount()
    } finally {
      vi.useRealTimers()
    }
  })

  it('distinguishes third-party API Key, Vertex, official AI Studio, and OAuth Gemini accounts directly in AccountUsageCell', async () => {
    const i18n = createI18n({
      legacy: false,
      locale: 'en',
      messages: { en, zh }
    })

    // 1. Third-party Gemini API Key: no AI Studio badge, no simulated quota note, no getUsage call, shows todayStats.
    getUsage.mockClear()
    const thirdParty = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 5001,
          platform: 'gemini',
          type: 'apikey',
          credentials: { base_url: 'https://relay.example.com', tier_id: 'aistudio_free' },
          extra: {}
        }),
        todayStats: { requests: 4, tokens: 500, cost: 0.12, standard_cost: 0.12, user_cost: 0.15 }
      },
      global: { plugins: [i18n], stubs: { UsageProgressBar: true, AccountQuotaInfo: true } }
    })
    await flushPromises()
    expect(thirdParty.text()).toContain('Third-party API Key')
    expect(thirdParty.text()).not.toContain('ai studio')
    expect(thirdParty.text()).not.toContain('Simulated quota')
    expect(thirdParty.text()).toContain('4 req')
    expect(getUsage).not.toHaveBeenCalled()

    // 2. Gemini Vertex SA with project_id and no oauth_type: must say Agent Platform (Vertex), NOT gcp standard.
    getUsage.mockClear()
    const vertex = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 5002,
          platform: 'gemini',
          type: 'service_account',
          credentials: { tier_id: 'vertex', project_id: 'vertex-proj', location: 'global' },
          extra: {},
          quota_daily_limit: 50,
          quota_daily_used: 10
        }),
        todayStats: { requests: 2, tokens: 200, cost: 0.05, standard_cost: 0.05, user_cost: 0.05 }
      },
      global: { plugins: [i18n], stubs: { UsageProgressBar: true, AccountQuotaInfo: true } }
    })
    await flushPromises()
    expect(vertex.text()).toContain('Agent Platform (Vertex)')
    expect(vertex.text()).not.toContain('gcp standard')
    expect(vertex.text()).not.toContain('Simulated quota')
    expect(vertex.findAll('usage-progress-bar-stub').length).toBeGreaterThan(0)
    expect(getUsage).not.toHaveBeenCalled()

    // 3. Official AI Studio API Key: renders ai studio label and fetches local usage windows.
    getUsage.mockClear()
    getUsage.mockResolvedValueOnce({ gemini_pro_daily: { utilization: 10, resets_at: null } })
    const official = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 5003,
          platform: 'gemini',
          type: 'apikey',
          credentials: { base_url: 'https://generativelanguage.googleapis.com', tier_id: 'aistudio_paid' },
          extra: {}
        })
      },
      global: { plugins: [i18n], stubs: { UsageProgressBar: true, AccountQuotaInfo: true } }
    })
    await flushPromises()
    expect(official.text()).toContain('ai studio paid')
    expect(getUsage).toHaveBeenCalledTimes(1)

    // 4. Gemini Code Assist OAuth: renders gcp standard label and quota policy help tooltip.
    getUsage.mockClear()
    getUsage.mockResolvedValueOnce({ gemini_shared_daily: { utilization: 20, resets_at: null } })
    const oauth = mount(AccountUsageCell, {
      props: {
        account: makeAccount({
          id: 5004,
          platform: 'gemini',
          type: 'oauth',
          credentials: { oauth_type: 'code_assist', project_id: 'gcp-proj', tier_id: 'gcp_standard' },
          extra: {}
        })
      },
      global: { plugins: [i18n], stubs: { UsageProgressBar: true, AccountQuotaInfo: true } }
    })
    await flushPromises()
    expect(oauth.text()).toContain('gcp standard')
    expect(oauth.text()).toContain('Simulated quota')
    expect(getUsage).toHaveBeenCalledTimes(1)
  })
})
