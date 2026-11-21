import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'

// t() 回显 key，便于断言文案键
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

import UserPlatformQuotaCell from '../UserPlatformQuotaCell.vue'
import type { PlatformQuotaItem } from '@/api/admin/users'

function item(over: Partial<PlatformQuotaItem> & { platform: PlatformQuotaItem['platform'] }): PlatformQuotaItem {
  return {
    daily_limit_usd: null, weekly_limit_usd: null, monthly_limit_usd: null,
    daily_usage_usd: 0, weekly_usage_usd: 0, monthly_usage_usd: 0,
    ...over,
  } as PlatformQuotaItem
}

describe('UserPlatformQuotaCell', () => {
  it('quotas 为 undefined 时渲染加载占位 …', () => {
    const w = mount(UserPlatformQuotaCell, { props: { quotas: undefined } })
    expect(w.text()).toContain('…')
    expect(w.html()).not.toContain('admin.users.platformQuota.cellNotConfigured')
  })

  it('空数组渲染「未配置」', () => {
    const w = mount(UserPlatformQuotaCell, { props: { quotas: [] } })
    expect(w.html()).toContain('admin.users.platformQuota.cellNotConfigured')
  })

  it('平台有记录但全部 limit 为 null 时视为未配置', () => {
    const w = mount(UserPlatformQuotaCell, {
      props: { quotas: [item({ platform: 'openai', daily_usage_usd: 5 })] },
    })
    expect(w.html()).toContain('admin.users.platformQuota.cellNotConfigured')
  })

  it('已配置平台渲染 已用/限额，null 档显示 —，金额去尾零', () => {
    const w = mount(UserPlatformQuotaCell, {
      props: {
        quotas: [
          item({ platform: 'anthropic', daily_limit_usd: 100, daily_usage_usd: 30,
                 weekly_limit_usd: null, weekly_usage_usd: 0,
                 monthly_limit_usd: 2000, monthly_usage_usd: 90.5 }),
        ],
      },
    })
    const html = w.html()
    expect(w.text()).toContain('Anthropic')
    expect(w.text()).not.toContain('anthropic')
    expect(html).toContain('30/100')
    expect(html).toContain('0/—')
    expect(html).toContain('90.5/2000')
  })

  it('零限额仍显示配置和用量，不视为无限额', () => {
    const w = mount(UserPlatformQuotaCell, {
      props: { quotas: [item({ platform: 'openai', daily_limit_usd: 0 })] },
    })
    expect(w.text()).toContain('OpenAI')
    expect(w.text()).toContain('0/0')
    expect(w.text()).not.toContain('admin.users.platformQuota.cellNotConfigured')
  })

  it('多平台按清单顺序，未登记历史平台稳定排在最后', () => {
    const w = mount(UserPlatformQuotaCell, {
      props: {
        quotas: [
          item({ platform: 'hist-zeta', daily_limit_usd: 3 }),
          item({ platform: 'gemini', monthly_limit_usd: 50 }),
          item({ platform: 'hist-alpha', daily_limit_usd: 4 }),
          item({ platform: 'anthropic', daily_limit_usd: 10 }),
          item({ platform: 'openai', daily_usage_usd: 9 }),
        ],
      },
    })
    const labels = Array.from(w.element.children, row => row.firstElementChild?.textContent?.trim())
    expect(labels).toEqual(['Anthropic', 'Gemini', 'hist-zeta', 'hist-alpha'])
  })
})
