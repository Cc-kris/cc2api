import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { ModelSquareModel, ModelSquareTierPrice, ModelSquareUnitPrice } from '@/api/modelSquare'
import ModelSquareTable from '../ModelSquareTable.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@tanstack/vue-virtual', async () => {
  const { ref } = await import('vue')
  return {
    useVirtualizer: () => ref({
      getVirtualItems: () => [{ index: 0, start: 0 }],
      getTotalSize: () => 84,
      measureElement: vi.fn(),
    }),
  }
})

function price(value: string): ModelSquareUnitPrice {
  return { original: value, multiplier_price: value, unit: 'per_1m_cache_tokens' }
}

function tier(index: number, five: string | null, hour: string | null): ModelSquareTierPrice {
  return {
    min_tokens: index * 100,
    max_tokens: index === 2 ? null : (index + 1) * 100,
    sort_order: index,
    input: null,
    output: null,
    cache_read: null,
    cache_write: five ? price(five) : null,
    cache_write_1h: hour ? price(hour) : null,
    per_request: null,
  }
}

function cacheWriteCells(tiers: ModelSquareTierPrice[]) {
  const item: ModelSquareModel = {
    name: 'model',
    billing_mode: 'token',
    prices: {
      input: null,
      output: null,
      cache_read: null,
      cache_write_5m: price('91'),
      cache_write_1h: price('92'),
    },
    fast_prices: null,
    tiers,
  }
  const wrapper = mount(ModelSquareTable, {
    props: { items: [item], loading: false, loadingMore: false, hasMore: false },
    global: { stubs: { Icon: true } },
  })
  return [
    wrapper.get('[data-testid="model-square-desktop-cache_write-cell"]'),
    wrapper.get('[data-testid="model-square-mobile-cache_write-prices"]'),
  ]
}

const first = '0 ≤ modelSquare.tokens < 100'
const second = '100 ≤ modelSquare.tokens < 200'
const last = 'modelSquare.tokens ≥ 200'
const five = 'modelSquare.columns.cacheWrite5m'
const hour = 'modelSquare.columns.cacheWrite1h'
const tierSelector = '[data-testid="model-square-tier-price"]'

enableAutoUnmount(afterEach)

describe('ModelSquareTable desktop and mobile cache writes', () => {
  it.each([
    {
      name: 'both durations in each tier',
      tiers: [tier(0, '11', '12'), tier(1, '21', '22')],
      expected: [[`${first} · ${five}`, '$11'], [`${first} · ${hour}`, '$12'],
        [`${second} · ${five}`, '$21'], [`${second} · ${hour}`, '$22']],
    },
    {
      name: 'only 1h',
      tiers: [tier(2, null, '32')],
      expected: [[`${last} · ${hour}`, '$32']],
    },
    {
      name: 'mixed durations',
      tiers: [tier(0, '11', '12'), tier(1, '21', null), tier(2, null, '32')],
      expected: [[`${first} · ${five}`, '$11'], [`${first} · ${hour}`, '$12'],
        [`${second} · ${five}`, '$21'], [`${last} · ${hour}`, '$32']],
    },
    {
      name: 'original titles with only 5m',
      tiers: [tier(0, '11', null), tier(1, '21', null)],
      expected: [[first, '$11'], [second, '$21']],
    },
  ])('renders $name in tier order', ({ tiers, expected }) => {
    for (const cell of cacheWriteCells(tiers)) {
      const entries = cell.findAll(tierSelector)
      expect(entries).toHaveLength(expected.length)
      entries.forEach((entry, index) => {
        expect(entry.get('div').text()).toBe(expected[index][0])
        expect(entry.text()).toContain(expected[index][1])
      })
      expect(cell.text()).not.toMatch(/\$9[12]|—/)
    }
  })

  it.each([
    { name: 'no tiers', tiers: [] },
    { name: 'tiers without cache writes', tiers: [tier(0, null, null), tier(1, null, null)] },
  ])('uses non-tier prices for $name', ({ tiers }) => {
    for (const cell of cacheWriteCells(tiers)) {
      expect(cell.findAll(tierSelector)).toHaveLength(0)
      expect(cell.text()).toContain(five + '$91')
      expect(cell.text()).toContain(hour + '$92')
    }
  })
})
