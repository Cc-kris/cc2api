import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import UserTokenRanking from '../UserTokenRanking.vue'

const getUserBreakdown = vi.hoisted(() => vi.fn())

vi.mock('@/api/admin/dashboard', () => ({
  getUserBreakdown,
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

describe('UserTokenRanking', () => {
  beforeEach(() => {
    getUserBreakdown.mockReset()
    getUserBreakdown.mockResolvedValue({
      users: [
        {
          user_id: 7,
          email: 'alex@example.com',
          input_tokens: 500,
          output_tokens: 400,
          cache_tokens: 300,
          total_tokens: 1200,
          requests: 3,
          cost: 0.15,
          actual_cost: 0.12,
          account_cost: 0.1,
        },
        {
          user_id: 99,
          email: '',
          input_tokens: 100,
          output_tokens: 50,
          cache_tokens: 0,
          total_tokens: 150,
          requests: 1,
          cost: 0.02,
          actual_cost: 0.02,
          account_cost: 0.01,
        },
      ],
    })
  })

  it('calls user-breakdown with sort_by whitelist, shows deleted badge, and emits userClick with email', async () => {
    const wrapper = mount(UserTokenRanking, {
      props: {
        active: true,
        startDate: '2026-08-01',
        endDate: '2026-08-29',
      },
    })
    await flushPromises()

    const userButtons = wrapper.findAll('tbody button')
    expect(userButtons[0].attributes('type')).toBe('button')
    expect(userButtons[0].text()).toBe('alex@example.com')
    expect(wrapper.findAll('[data-testid="ranking-deleted-user-badge"]')).toHaveLength(1)
    expect(wrapper.get('tbody tr td:last-child').text()).toBe('0.12000000')

    await userButtons[0].trigger('click')
    expect(wrapper.emitted('userClick')).toEqual([[7, 'alex@example.com']])
    expect(getUserBreakdown).toHaveBeenCalledWith(expect.objectContaining({
      start_date: '2026-08-01',
      end_date: '2026-08-29',
      sort_by: 'total_tokens',
      limit: 50,
    }))

    await wrapper.get('[data-testid="ranking-sort-select"]').setValue('actual_cost')
    await flushPromises()
    expect(getUserBreakdown).toHaveBeenLastCalledWith(expect.objectContaining({
      sort_by: 'actual_cost',
      limit: 50,
    }))
  })

  it('reloads with shared filters and discards stale responses', async () => {
    let resolveFirst: (v: unknown) => void = () => {}
    let resolveSecond: (v: unknown) => void = () => {}
    getUserBreakdown
      .mockReturnValueOnce(new Promise((r) => { resolveFirst = r }))
      .mockReturnValueOnce(new Promise((r) => { resolveSecond = r }))

    const wrapper = mount(UserTokenRanking, {
      props: { active: true, startDate: '2026-08-01', endDate: '2026-08-29', userId: 9 },
    })
    await wrapper.setProps({ startDate: '2026-08-10', endDate: '2026-08-20', userId: 11 })

    resolveSecond({
      users: [{ user_id: 11, email: 'new@example.com', input_tokens: 1, output_tokens: 1, cache_tokens: 0, total_tokens: 2, requests: 1, cost: 0.01, actual_cost: 0.01, account_cost: 0.01 }],
    })
    await flushPromises()
    expect(wrapper.text()).toContain('new@example.com')

    resolveFirst({
      users: [{ user_id: 9, email: 'old@example.com', input_tokens: 1, output_tokens: 1, cache_tokens: 0, total_tokens: 2, requests: 1, cost: 0.01, actual_cost: 0.01, account_cost: 0.01 }],
    })
    await flushPromises()
    expect(wrapper.text()).toContain('new@example.com')
    expect(wrapper.text()).not.toContain('old@example.com')
  })
})
