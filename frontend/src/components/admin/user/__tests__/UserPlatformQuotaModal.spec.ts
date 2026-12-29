import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { platformQuotaPlatforms } from '@/api/admin/users'
import {
  BUILTIN_PLATFORM_CATALOG,
  listQuotaPlatforms,
  resetPlatformCatalog,
  setPlatformCatalog,
} from '@/constants/platformCatalog'

const apiMocks = vi.hoisted(() => ({
  getPlatformQuotas: vi.fn(),
  updatePlatformQuotas: vi.fn(),
  resetPlatformQuotaWindow: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    users: {
      getPlatformQuotas: apiMocks.getPlatformQuotas,
      updatePlatformQuotas: apiMocks.updatePlatformQuotas,
      resetPlatformQuotaWindow: apiMocks.resetPlatformQuotaWindow,
    },
  },
}))

const showErrorMock = vi.hoisted(() => vi.fn())
const showSuccessMock = vi.hoisted(() => vi.fn())

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showSuccess: showSuccessMock,
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string>) => {
        if (params) {
          return key.replace(/\{(\w+)\}/g, (_, k) => params[k] ?? '')
        }
        return key
      },
    }),
  }
})

vi.mock('@/components/common/BaseDialog.vue', () => ({
  default: {
    name: 'BaseDialog',
    props: ['show', 'title', 'width'],
    template: '<div v-if="show"><slot /><slot name="footer" /></div>',
  },
}))

import UserPlatformQuotaModal from '../UserPlatformQuotaModal.vue'
import type { UserSubscription } from '@/types'

function makeUser(overrides: { subscriptions?: UserSubscription[] } = {}) {
  return { id: 99, email: 'u@example.com', ...overrides } as any
}

/** 挂载并触发 show：false → true，确保 watch 被激活 */
async function mountAndOpen(extraProps: Record<string, unknown> = {}) {
  const w = mount(UserPlatformQuotaModal, {
    props: { show: false, user: makeUser(), ...extraProps },
  })
  await w.setProps({ show: true })
  await flushPromises()
  return w
}

beforeEach(() => {
  setActivePinia(createPinia())
  vi.clearAllMocks()
  apiMocks.getPlatformQuotas.mockResolvedValue({ platform_quotas: [] })
  apiMocks.updatePlatformQuotas.mockResolvedValue({ platform_quotas: [] })
  apiMocks.resetPlatformQuotaWindow.mockResolvedValue({ platform_quotas: [] })
})

describe('UserPlatformQuotaModal', () => {
  it('挂载并 show=true 时调用 getPlatformQuotas', async () => {
    await mountAndOpen()
    expect(apiMocks.getPlatformQuotas).toHaveBeenCalledWith(99)
  })

  it('空数据渲染清单中的全部 platform 行（顺序同清单）', async () => {
    const w = await mountAndOpen()
    const rows = w.findAll('tbody tr')
    expect(rows.map((r) => r.find('td').text())).toEqual(listQuotaPlatforms().map(platform => platform.display_name))
    expect(rows.map((r) => r.find('td').text())).not.toContain('Ollama')
  })

  it('已有数据正确填充 limit input', async () => {
    apiMocks.getPlatformQuotas.mockResolvedValueOnce({
      platform_quotas: [
        { platform: 'anthropic', daily_limit_usd: 10, weekly_limit_usd: null, monthly_limit_usd: null,
          daily_usage_usd: 3.2, weekly_usage_usd: 0, monthly_usage_usd: 0 },
      ],
    })
    const w = await mountAndOpen()
    const inputs = w.findAll('input[type=number]')
    // All catalog platforms × 3 windows.
    expect(inputs.length).toBe(platformQuotaPlatforms().length * 3)
    // 第一个 input 是 anthropic.daily = 10
    expect((inputs[0].element as HTMLInputElement).value).toBe('10')
  })

  it('保存提交完整 platform payload', async () => {
    apiMocks.getPlatformQuotas.mockResolvedValueOnce({
      platform_quotas: [
        { platform: 'openai', daily_limit_usd: null, weekly_limit_usd: 20, monthly_limit_usd: null,
          daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0 },
      ],
    })
    const w = await mountAndOpen()
    // 找到「保存」按钮（包含中文「保存」字样的按钮）
    const buttons = w.findAll('button')
    const saveBtn = buttons.find((b) => b.text() === 'admin.users.platformQuota.save')
    expect(saveBtn).toBeTruthy()
    await saveBtn!.trigger('click')
    await flushPromises()
    expect(apiMocks.updatePlatformQuotas).toHaveBeenCalledTimes(1)
    const [uid, payload] = apiMocks.updatePlatformQuotas.mock.calls[0]
    expect(uid).toBe(99)
    expect(payload).toHaveLength(platformQuotaPlatforms().length)
    const openai = payload.find((p: any) => p.platform === 'openai')
    expect(openai.weekly_limit_usd).toBe(20)
  })

  it('数据加载前不渲染平台行，避免清单外的空绑定', async () => {
    let resolveLoad: (value: unknown) => void = () => {}
    apiMocks.getPlatformQuotas.mockReturnValueOnce(new Promise((resolve) => { resolveLoad = resolve }))
    const w = mount(UserPlatformQuotaModal, { props: { show: false, user: makeUser() } })
    await w.setProps({ show: true })
    expect(w.findAll('tbody tr')).toHaveLength(0)
    resolveLoad({ platform_quotas: [] })
    await flushPromises()
    expect(w.findAll('tbody tr').map((r) => r.find('td').text())).toEqual(listQuotaPlatforms().map(platform => platform.display_name))
  })

  it('清单新增平台时按清单顺序渲染', async () => {
    const builtin = BUILTIN_PLATFORM_CATALOG.platforms
    setPlatformCatalog({
      ...BUILTIN_PLATFORM_CATALOG,
      platforms: [...builtin, {
        id: 'testprov', display_name: 'Test Provider', gateway: 'none',
        cn_provider: false, group_platform: true, quota_platform: true,
      }],
    })
    try {
      const w = await mountAndOpen()
      const platforms = w.findAll('tbody tr').map((r) => r.find('td').text())
      expect(platforms).toContain('Test Provider')
      expect(platforms).toEqual(listQuotaPlatforms().map(platform => platform.display_name))
      const saveBtn = w.findAll('button')
        .find((b) => b.text() === 'admin.users.platformQuota.save')
      await saveBtn!.trigger('click')
      await flushPromises()
      const [, payload] = apiMocks.updatePlatformQuotas.mock.calls[0]
      expect(payload.map((p: any) => p.platform)).toContain('testprov')
    } finally {
      resetPlatformCatalog()
    }
  })

  it('加载失败仍显示完整清单，重试成功前不能覆盖已有额度', async () => {
    apiMocks.getPlatformQuotas.mockRejectedValueOnce(new Error('boom'))
    const w = await mountAndOpen()
    const rows = w.findAll('tbody tr')
    expect(rows.map((r) => r.find('td').text())).toEqual(listQuotaPlatforms().map(platform => platform.display_name))
    expect(w.get('[role=alert]').text()).toBe('admin.users.platformQuota.loadFailed')
    const save = () => w.findAll('button').find((b) => b.text() === 'admin.users.platformQuota.save')!
    expect(save().attributes('disabled')).toBeDefined()
    await save().trigger('click')
    expect(apiMocks.updatePlatformQuotas).not.toHaveBeenCalled()

    apiMocks.getPlatformQuotas.mockResolvedValueOnce({ platform_quotas: [
      { platform: 'openai', daily_limit_usd: 0, weekly_limit_usd: 20, monthly_limit_usd: null },
    ] })
    await w.findAll('button').find((b) => b.text() === 'admin.users.platformQuota.retryLoad')!.trigger('click')
    await flushPromises()
    expect(w.find('[role=alert]').exists()).toBe(false)
    expect(save().attributes('disabled')).toBeUndefined()
    await save().trigger('click')
    await flushPromises()
    const [, payload] = apiMocks.updatePlatformQuotas.mock.calls[0]
    expect(payload.map((p: any) => p.platform)).toEqual(platformQuotaPlatforms())
    expect(payload.find((p: any) => p.platform === 'openai')).toEqual({
      platform: 'openai', daily_limit_usd: 0, weekly_limit_usd: 20, monthly_limit_usd: null,
    })
  })

  it('只改目标窗口：其他平台与其他窗口的值原样提交', async () => {
    apiMocks.getPlatformQuotas.mockResolvedValueOnce({
      platform_quotas: [
        { platform: 'anthropic', daily_limit_usd: 0, weekly_limit_usd: 12, monthly_limit_usd: 34,
          daily_usage_usd: 1, weekly_usage_usd: 2, monthly_usage_usd: 3 },
        { platform: 'seedace', daily_limit_usd: 7, weekly_limit_usd: null, monthly_limit_usd: null,
          daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0 },
      ],
    })
    const w = await mountAndOpen()
    const openaiRow = w.findAll('tbody tr').find((r) => r.find('td').text() === 'OpenAI')!
    const openaiInputs = openaiRow.findAll('input[type=number]')
    await openaiInputs[1].setValue('9.5') // openai.weekly
    await w.findAll('button')
      .find((b) => b.text() === 'admin.users.platformQuota.save')!.trigger('click')
    await flushPromises()

    const [, payload] = apiMocks.updatePlatformQuotas.mock.calls[0]
    const byPlatform = Object.fromEntries(payload.map((p: any) => [p.platform, p]))
    expect(byPlatform.openai).toEqual({
      platform: 'openai',
      daily_limit_usd: null,
      weekly_limit_usd: 9.5,
      monthly_limit_usd: null,
    })
    expect(byPlatform.anthropic).toEqual({
      platform: 'anthropic',
      daily_limit_usd: 0,
      weekly_limit_usd: 12,
      monthly_limit_usd: 34,
    })
    expect(byPlatform.seedace).toEqual({
      platform: 'seedace',
      daily_limit_usd: 7,
      weekly_limit_usd: null,
      monthly_limit_usd: null,
    })
  })

  it('全部清空把所有 limit 置 null（确认通过）', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)
    apiMocks.getPlatformQuotas.mockResolvedValueOnce({
      platform_quotas: [
        { platform: 'anthropic', daily_limit_usd: 10, weekly_limit_usd: 50, monthly_limit_usd: 100,
          daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0 },
      ],
    })
    const w = await mountAndOpen()
    const buttons = w.findAll('button')
    const clearBtn = buttons.find((b) => b.text() === 'admin.users.platformQuota.clearAll')
    expect(clearBtn).toBeTruthy()
    await clearBtn!.trigger('click')
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    const inputs = w.findAll('input[type=number]')
    for (const inp of inputs) {
      expect((inp.element as HTMLInputElement).value).toBe('')
    }
    confirmSpy.mockRestore()
  })

  it('全部清空 confirm 取消则保持原值', async () => {
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    apiMocks.getPlatformQuotas.mockResolvedValueOnce({
      platform_quotas: [
        { platform: 'anthropic', daily_limit_usd: 10, weekly_limit_usd: 50, monthly_limit_usd: 100,
          daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0 },
      ],
    })
    const w = await mountAndOpen()
    const clearBtn = w.findAll('button').find((b) => b.text() === 'admin.users.platformQuota.clearAll')
    await clearBtn!.trigger('click')
    await flushPromises()
    expect(confirmSpy).toHaveBeenCalledTimes(1)
    // anthropic daily 应保持 10（未被清空）
    const inputs = w.findAll('input[type=number]')
    const dailyVal = (inputs[0].element as HTMLInputElement).value
    expect(dailyVal).toBe('10')
    confirmSpy.mockRestore()
  })

  // 只有已保存限额的平台在后端有配额记录，重置按钮才可用
  const anthropicConfigured = {
    platform_quotas: [
      {
        platform: 'anthropic',
        daily_limit_usd: 10,
        weekly_limit_usd: null,
        monthly_limit_usd: null,
        daily_usage_usd: 0,
        weekly_usage_usd: 0,
        monthly_usage_usd: 0,
      },
    ],
  }

  it('未配置限额的平台重置按钮禁用并提示不可用', async () => {
    const w = await mountAndOpen()
    const resetBtns = w.findAll('button').filter((b) => b.text() === '↻')
    expect(resetBtns.length).toBe(platformQuotaPlatforms().length * 3) // 14 quota platforms × 3 windows
    for (const b of resetBtns) {
      expect((b.element as HTMLButtonElement).disabled).toBe(true)
      expect(b.attributes('title')).toBe('admin.users.platformQuota.reset.unavailable')
    }
  })

  it('已保存限额的平台重置按钮可用，其余仍禁用', async () => {
    apiMocks.getPlatformQuotas.mockResolvedValue(anthropicConfigured)
    const w = await mountAndOpen()
    const resetBtns = w.findAll('button').filter((b) => b.text() === '↻')
    const enabled = resetBtns.filter((b) => !(b.element as HTMLButtonElement).disabled)
    expect(enabled.length).toBe(3) // anthropic 的 daily/weekly/monthly
    expect(enabled[0].attributes('title')).toBe('admin.users.platformQuota.reset.button')
  })

  it('重置按钮 confirm 取消则不调用 API', async () => {
    apiMocks.getPlatformQuotas.mockResolvedValue(anthropicConfigured)
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    const w = await mountAndOpen()
    const resetBtns = w.findAll('button').filter((b) => b.text() === '↻')
    expect(resetBtns.length).toBeGreaterThan(0)
    await resetBtns[0].trigger('click')
    await flushPromises()
    expect(apiMocks.resetPlatformQuotaWindow).not.toHaveBeenCalled()
    confirmSpy.mockRestore()
  })

  it('重置按钮 confirm 确认则调用 API', async () => {
    apiMocks.getPlatformQuotas.mockResolvedValue(anthropicConfigured)
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const w = await mountAndOpen()
    const resetBtns = w.findAll('button').filter((b) => b.text() === '↻')
    await resetBtns[0].trigger('click') // 第一个是 anthropic.daily
    await flushPromises()
    expect(apiMocks.resetPlatformQuotaWindow).toHaveBeenCalledWith(99, 'anthropic', 'daily')
    confirmSpy.mockRestore()
  })

  describe('subscription warning banner', () => {
    it('displays subscription warning when user has active subscription', async () => {
      const w = mount(UserPlatformQuotaModal, {
        props: {
          show: true,
          user: makeUser({
            subscriptions: [
              {
                id: 1, user_id: 99, group_id: 1, status: 'active',
                starts_at: '2026-01-01T00:00:00Z', expires_at: null,
                daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0,
                daily_window_start: null, weekly_window_start: null, monthly_window_start: null,
                created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
              } as UserSubscription,
            ],
          }),
        },
      })
      await flushPromises()
      expect(w.html()).toContain('admin.users.platformQuota.subscriptionWarning')
    })

    it('hides subscription warning when user has only expired subscriptions', async () => {
      const w = mount(UserPlatformQuotaModal, {
        props: {
          show: true,
          user: makeUser({
            subscriptions: [
              {
                id: 2, user_id: 99, group_id: 1, status: 'expired',
                starts_at: '2025-01-01T00:00:00Z', expires_at: '2025-12-31T00:00:00Z',
                daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0,
                daily_window_start: null, weekly_window_start: null, monthly_window_start: null,
                created_at: '2025-01-01T00:00:00Z', updated_at: '2025-12-31T00:00:00Z',
              } as UserSubscription,
            ],
          }),
        },
      })
      await flushPromises()
      expect(w.html()).not.toContain('admin.users.platformQuota.subscriptionWarning')
    })

    it('hides subscription warning when subscriptions is empty array', async () => {
      const w = mount(UserPlatformQuotaModal, {
        props: {
          show: true,
          user: makeUser({ subscriptions: [] }),
        },
      })
      await flushPromises()
      expect(w.html()).not.toContain('admin.users.platformQuota.subscriptionWarning')
    })
  })

  it('rejects negative and non-finite quota values without calling updatePlatformQuotas', async () => {
    const w = await mountAndOpen()
    const setupState = (w.vm as any).$?.setupState
    setupState.quotas[0].daily_limit_usd = -5
    setupState.quotas[1].weekly_limit_usd = Number.POSITIVE_INFINITY
    await w.findAll('button').find((b) => b.text() === 'admin.users.platformQuota.save')!.trigger('click')
    await flushPromises()

    expect(apiMocks.updatePlatformQuotas).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledTimes(1)
  })
})
