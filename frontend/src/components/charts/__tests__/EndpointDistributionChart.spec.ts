import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import EndpointDistributionChart from '../EndpointDistributionChart.vue'

const messages: Record<string, string> = {
  'usage.endpointDistribution': 'Endpoint Distribution',
  'usage.endpoint': 'Endpoint',
  'admin.dashboard.requests': 'Requests',
  'admin.dashboard.tokens': 'Tokens',
  'admin.dashboard.actual': 'Actual',
  'admin.dashboard.standard': 'Standard',
  'admin.dashboard.noDataAvailable': 'No data available',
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

describe('EndpointDistributionChart', () => {
  it('stacks donut above scrollable table to prevent right-edge clipping', () => {
    const wrapper = mount(EndpointDistributionChart, {
      props: {
        endpointStats: [
          {
            endpoint: '/v1/chat/completions',
            requests: 12,
            total_tokens: 2400,
            cost: 1.25,
            actual_cost: 0.75,
          },
        ],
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
  })
})
