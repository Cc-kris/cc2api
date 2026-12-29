import { describe, it, expect, vi } from 'vitest'
import { mount } from '@vue/test-utils'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

vi.mock('vue-chartjs', () => ({
  Doughnut: {
    name: 'Doughnut',
    props: ['data', 'options'],
    template: '<div data-testid="doughnut-chart" />',
  },
}))

vi.mock('chart.js', () => ({
  Chart: { register: vi.fn() },
  CategoryScale: {},
  LinearScale: {},
  PointElement: {},
  LineElement: {},
  ArcElement: {},
  Title: {},
  Tooltip: {},
  Legend: {},
  Filler: {},
}))

import UserDashboardCharts from '../UserDashboardCharts.vue'
import type { ModelStat } from '@/types'

function mountCharts(models: ModelStat[]) {
  return mount(UserDashboardCharts, {
    props: {
      loading: false,
      startDate: '2026-12-01',
      endDate: '2026-12-29',
      granularity: 'day',
      trend: [],
      models,
    },
    global: {
      stubs: {
        DateRangePicker: true,
        Select: true,
        LoadingSpinner: true,
        TokenUsageTrend: true,
      },
    },
  })
}

function makeModel(over: Partial<ModelStat> = {}): ModelStat {
  return {
    model: 'claude-sonnet-4-5',
    requests: 12,
    input_tokens: 1000,
    output_tokens: 500,
    cache_creation_tokens: 0,
    cache_read_tokens: 0,
    total_tokens: 1500,
    actual_cost: 0.1234,
    account_cost: 0.1,
    ...over,
  }
}

describe('UserDashboardCharts', () => {
  it('hides the standard cost column and renders actual_cost when cost is omitted', () => {
    const wrapper = mountCharts([makeModel()])
    const headers = wrapper.findAll('thead th').map((th) => th.text())
    const cells = wrapper.findAll('tbody tr td').map((td) => td.text())

    expect(headers).toContain('dashboard.actual')
    expect(headers).not.toContain('dashboard.standard')
    expect(cells).toContain('$0.1234')
    expect(cells).toHaveLength(4)
  })

  it('shows both actual and standard cost columns when cost is provided', () => {
    const wrapper = mountCharts([makeModel({ cost: 0.25, actual_cost: 0.1234 })])
    const headers = wrapper.findAll('thead th').map((th) => th.text())
    const cells = wrapper.findAll('tbody tr td').map((td) => td.text())

    expect(headers).toContain('dashboard.actual')
    expect(headers).toContain('dashboard.standard')
    expect(cells).toContain('$0.1234')
    expect(cells).toContain('$0.2500')
    expect(cells).toHaveLength(5)
  })

  it('safely formats missing cost as $0.0000 when another row includes finite cost', () => {
    const wrapper = mountCharts([
      makeModel({ model: 'model-with-cost', cost: 0.5, actual_cost: 0.2 }),
      makeModel({ model: 'model-without-cost', cost: undefined, actual_cost: 0.1 }),
    ])
    const headers = wrapper.findAll('thead th').map((th) => th.text())
    const rows = wrapper.findAll('tbody tr')

    expect(headers).toContain('dashboard.standard')
    expect(rows).toHaveLength(2)
    expect(rows[0].findAll('td')[4].text()).toBe('$0.5000')
    expect(rows[1].findAll('td')[4].text()).toBe('$0.0000')
  })

  it('shows empty state and hides standard cost column when models is empty', () => {
    const wrapper = mountCharts([])
    const headers = wrapper.findAll('thead th').map((th) => th.text())

    expect(headers).not.toContain('dashboard.standard')
    expect(wrapper.text()).toContain('dashboard.noDataAvailable')
  })
})
