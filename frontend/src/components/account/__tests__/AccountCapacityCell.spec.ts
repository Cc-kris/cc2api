import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import AccountCapacityCell from '../AccountCapacityCell.vue'
import QuotaBadge from '../QuotaBadge.vue'
import en from '@/i18n/locales/en'
import type { Account } from '@/types'

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en } })

const makeAccount = (overrides: Partial<Account> = {}): Account =>
  ({
    id: 5101,
    platform: 'gemini',
    type: 'service_account',
    concurrency: 3,
    current_concurrency: 0,
    quota_limit: 0,
    quota_used: 0,
    quota_daily_limit: 0,
    quota_daily_used: 0,
    quota_weekly_limit: 0,
    quota_weekly_used: 0,
    ...overrides
  }) as unknown as Account

const mountCell = (account: Account) =>
  mount(AccountCapacityCell, {
    props: { account },
    global: { plugins: [i18n] }
  })

describe('AccountCapacityCell Vertex service-account quota', () => {
  it('shows daily and total quota badges with used/limit amounts', () => {
    const wrapper = mountCell(
      makeAccount({
        quota_daily_limit: 50,
        quota_daily_used: 12.5,
        quota_limit: 500,
        quota_used: 123.456
      })
    )

    const badges = wrapper.findAllComponents(QuotaBadge)
    expect(badges).toHaveLength(2)
    expect(badges[0].props()).toMatchObject({ used: 12.5, limit: 50, label: 'D' })
    expect(badges[1].props()).toMatchObject({ used: 123.456, limit: 500 })
    expect(badges[1].props('label')).toBeUndefined()
    expect(wrapper.text()).toContain('$12.50')
    expect(wrapper.text()).toContain('$50.00')
    expect(wrapper.text()).toContain('$123.46')
    expect(wrapper.text()).toContain('$500.00')
  })

  it('shows the weekly badge when a weekly limit is set', () => {
    const wrapper = mountCell(
      makeAccount({
        quota_weekly_limit: 200,
        quota_weekly_used: 80
      })
    )

    const badges = wrapper.findAllComponents(QuotaBadge)
    expect(badges).toHaveLength(1)
    expect(badges[0].props()).toMatchObject({ used: 80, limit: 200, label: 'W' })
  })

  it('hides quota badges when no Vertex quota limit is configured', () => {
    const wrapper = mountCell(makeAccount({ quota_used: 42 }))

    expect(wrapper.findAllComponents(QuotaBadge)).toHaveLength(0)
  })

  it('does not render quota badges for OAuth accounts even when a limit exists', () => {
    const wrapper = mountCell(
      makeAccount({
        type: 'oauth',
        quota_limit: 500,
        quota_used: 10
      })
    )

    expect(wrapper.findAllComponents(QuotaBadge)).toHaveLength(0)
  })
})
