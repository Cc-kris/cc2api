import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { Doughnut } from 'vue-chartjs'
import type { ModelStat, UserSpendingRankingItem } from '@/types'

import ModelDistributionChart from '../ModelDistributionChart.vue'

const messages: Record<string, string> = {
  'admin.dashboard.modelDistribution': 'Model Distribution',
  'admin.dashboard.spendingRankingTitle': 'User Spending Ranking',
  'admin.dashboard.viewModelDistribution': 'Model Distribution',
  'admin.dashboard.viewSpendingRanking': 'User Spending Ranking',
  'admin.dashboard.spendingRankingUser': 'User',
  'admin.dashboard.spendingRankingRequests': 'Requests',
  'admin.dashboard.spendingRankingTokens': 'Tokens',
  'admin.dashboard.spendingRankingSpend': 'Spend',
  'admin.dashboard.spendingRankingOther': 'Others',
  'admin.dashboard.model': 'Model',
  'admin.dashboard.requests': 'Requests',
  'admin.dashboard.tokens': 'Tokens',
  'admin.dashboard.actual': 'Actual',
  'admin.dashboard.standard': 'Standard',
  'admin.dashboard.metricTokens': 'By Tokens',
  'admin.dashboard.metricActualCost': 'By Actual Cost',
  'admin.dashboard.noDataAvailable': 'No data available',
  'admin.redeem.userPrefix': 'User #{id}',
}

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => messages[key] ?? key,
    }),
  }
})

vi.mock('vue-chartjs', () => ({
  Doughnut: {
    props: ['data'],
    template: '<div class="chart-data">{{ JSON.stringify(data) }}</div>',
  },
}))

describe('ModelDistributionChart', () => {
  const modelStats = [
    {
      model: 'model-a',
      requests: 8,
      input_tokens: 100,
      output_tokens: 50,
      cache_creation_tokens: 0,
      cache_read_tokens: 0,
      total_tokens: 1000,
      cost: 1.5,
      actual_cost: 0.2,
    },
    {
      model: 'model-b',
      requests: 3,
      input_tokens: 40,
      output_tokens: 20,
      cache_creation_tokens: 0,
      cache_read_tokens: 0,
      total_tokens: 500,
      cost: 0.5,
      actual_cost: 1.4,
    },
  ]

  it('uses total_tokens and token ordering by default', () => {
    const wrapper = mount(ModelDistributionChart, {
      props: {
        modelStats,
      },
      global: {
        stubs: {
          LoadingSpinner: true,
        },
      },
    })

    const chartData = JSON.parse(wrapper.find('.chart-data').text())
    expect(chartData.labels).toEqual(['model-a', 'model-b'])
    expect(chartData.datasets[0].data).toEqual([1000, 500])

    const rows = wrapper.findAll('tbody tr')
    expect(rows[0].text()).toContain('model-a')
    expect(rows[1].text()).toContain('model-b')
    const standardCost = rows[0].findAll('td')[5]
    expect(standardCost.classes()).toContain('text-gray-600')
    expect(standardCost.classes()).toContain('dark:text-gray-400')

    const options = (wrapper.vm as any).$?.setupState.doughnutOptions
    const label = options.plugins.tooltip.callbacks.label({
      label: 'model-a',
      raw: 1000,
      dataset: { data: [1000, 500] },
    })
    expect(label).toBe('model-a: 1.00K (66.7%)')
  })

  it('uses actual_cost and reorders rows in actual cost mode', () => {
    const wrapper = mount(ModelDistributionChart, {
      props: {
        modelStats,
        metric: 'actual_cost',
      },
      global: {
        stubs: {
          LoadingSpinner: true,
        },
      },
    })

    const chartData = JSON.parse(wrapper.find('.chart-data').text())
    expect(chartData.labels).toEqual(['model-b', 'model-a'])
    expect(chartData.datasets[0].data).toEqual([1.4, 0.2])

    const rows = wrapper.findAll('tbody tr')
    expect(rows[0].text()).toContain('model-b')
    expect(rows[1].text()).toContain('model-a')

    const options = (wrapper.vm as any).$?.setupState.doughnutOptions
    const label = options.plugins.tooltip.callbacks.label({
      label: 'model-b',
      raw: 1.4,
      dataset: { data: [1.4, 0.2] },
    })
    expect(label).toBe('model-b: $1.40 (87.5%)')
  })

  it('normalizes invalid metrics before ordering the selected model source', async () => {
    const rawStats = [NaN, null, Infinity, undefined, 2.75].map((value, i) => ({
      ...modelStats[0], model: `mapped-${i}`, total_tokens: value, actual_cost: value,
    }))
    const wrapper = mount(ModelDistributionChart, {
      props: { modelStats, mappingModelStats: rawStats as ModelStat[], source: 'mapping' },
    })

    for (const metric of ['tokens', 'actual_cost'] as const) {
      await wrapper.setProps({ metric })
      const data = wrapper.getComponent(Doughnut).props('data')
      expect(data.labels).toEqual(['mapped-4', 'mapped-0', 'mapped-1', 'mapped-2', 'mapped-3'])
      expect(data.datasets[0].data).toEqual([2.75, 0, 0, 0, 0])
    }
    expect(rawStats[2].actual_cost).toBe(Infinity)
  })

  it('normalizes ranking values and totals independently when computing Others', async () => {
    const rankingItems = [
      { user_id: 1, email: 'valid@example.test', actual_cost: 4, requests: 2, tokens: 3 },
      { user_id: 2, email: 'invalid@example.test', actual_cost: Infinity, requests: undefined, tokens: NaN },
      { user_id: 3, email: 'missing@example.test', actual_cost: null, requests: NaN, tokens: Infinity },
    ] as UserSpendingRankingItem[]
    const wrapper = mount(ModelDistributionChart, {
      props: {
        modelStats: [], enableRankingView: true, rankingItems,
        rankingTotalActualCost: 9, rankingTotalRequests: 8, rankingTotalTokens: 10,
      },
    })
    await wrapper.findAll('button').find((button) => button.text() === 'User Spending Ranking')!.trigger('click')
    const chart = () => wrapper.getComponent(Doughnut).props('data')
    const lastRowMetrics = () => wrapper.findAll('tbody tr').at(-1)!.findAll('td').slice(1).map((cell) => cell.text())
    expect(chart().labels?.at(-1)).toBe('Others')
    expect(chart().datasets[0].data).toEqual([4, 0, 0, 5])
    expect(lastRowMetrics()).toEqual(['6', '7', '$5.00'])

    await wrapper.setProps({ rankingTotalActualCost: Infinity, rankingTotalRequests: NaN, rankingTotalTokens: 10 })
    expect(chart().labels?.at(-1)).toBe('Others')
    expect(chart().datasets[0].data).toEqual([4, 0, 0, 0])
    expect(lastRowMetrics()).toEqual(['0', '7', '$0.0000'])
  })

  it('renders Others in the spending ranking table and uses a dedicated chart color', async () => {
    const wrapper = mount(ModelDistributionChart, {
      props: {
        modelStats: [],
        enableRankingView: true,
        rankingItems: [
          { user_id: 1, email: 'alpha@example.com', actual_cost: 12, requests: 10, tokens: 1000 },
          { user_id: 2, email: 'beta@example.com', actual_cost: 8, requests: 6, tokens: 600 },
        ],
        rankingTotalActualCost: 30,
        rankingTotalRequests: 20,
        rankingTotalTokens: 2000,
      },
      global: {
        stubs: {
          LoadingSpinner: true,
        },
      },
    })

    const rankingButton = wrapper.findAll('button').find((button) => button.text() === 'User Spending Ranking')
    expect(rankingButton).toBeTruthy()
    await rankingButton!.trigger('click')

    const chartData = JSON.parse(wrapper.find('.chart-data').text())
    expect(chartData.labels).toEqual([
      '#1 alpha@example.com',
      '#2 beta@example.com',
      'Others',
    ])
    expect(chartData.datasets[0].data).toEqual([12, 8, 10])
    expect(chartData.datasets[0].backgroundColor[0]).toBe('#3b82f6')
    expect(chartData.datasets[0].backgroundColor[2]).toBe('#94a3b8')
    expect(chartData.datasets[0].backgroundColor[2]).not.toBe(chartData.datasets[0].backgroundColor[0])

    const rows = wrapper.findAll('tbody tr')
    expect(rows).toHaveLength(3)
    expect(rows[2].text()).toContain('Others')
    expect(rows[2].text()).toContain('4')
    expect(rows[2].text()).toContain('400')
    expect(rows[2].text()).toContain('$10.00')
  })

  it('stacks donut above scrollable table to prevent right-edge clipping', async () => {
    const wrapper = mount(ModelDistributionChart, {
      props: {
        modelStats,
        enableRankingView: true,
        rankingItems: [
          { user_id: 1, email: 'alpha@example.com', actual_cost: 12, requests: 10, tokens: 1000 },
        ],
        rankingTotalActualCost: 12,
        rankingTotalRequests: 10,
        rankingTotalTokens: 1000,
      },
      global: {
        stubs: {
          LoadingSpinner: true,
        },
      },
    })

    expect(wrapper.classes()).toContain('min-w-0')
    const tableRegion = wrapper.get('[role="region"]')
    expect(tableRegion.classes()).toContain('overflow-auto')
    expect(tableRegion.classes()).toContain('min-w-0')
    expect(tableRegion.classes()).toContain('w-full')
    expect(tableRegion.element.parentElement?.className).toContain('flex-col')
    expect(wrapper.find('tbody tr td:last-child').classes()).toContain('tabular-nums')
    expect(wrapper.find('tbody tr td:last-child').classes()).toContain('whitespace-nowrap')

    const rankingButton = wrapper.findAll('button').find((button) => button.text() === 'User Spending Ranking')!
    await rankingButton.trigger('click')
    const rankingRegion = wrapper.get('[role="region"]')
    expect(rankingRegion.classes()).toContain('overflow-auto')
    expect(rankingRegion.classes()).toContain('min-w-0')
    expect(rankingRegion.element.parentElement?.className).toContain('flex-col')
  })
})
