import { describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import ModelSquareTable from '../ModelSquareTable.vue'
import type { ModelSquareModel } from '@/api/modelSquare'

vi.mock('@tanstack/vue-virtual', async () => {
  const { computed } = await import('vue')
  return {
    useVirtualizer: (options: any) => computed(() => ({
      getVirtualItems: () => Array.from({ length: options.value.count }, (_, index) => ({ index, start: index * 84 })),
      getTotalSize: () => options.value.count * 84,
      measureElement: () => undefined,
    })),
  }
})

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: { count?: number; value?: string }) => {
      if (params?.count != null) return `${key}:${params.count}`
      if (params?.value != null) return `${key}:${params.value}`
      return key
    },
  }),
}))

const inputPrice = { original: '2.50000000', multiplier_price: '2.75000000', unit: 'per_1m_tokens' as const }
const item: ModelSquareModel = {
  name: 'gpt-5.5',
  billing_mode: 'token',
  prices: {
    input: inputPrice,
    output: null,
    cache_read: null,
    cache_write_5m: null,
    cache_write_1h: null,
  },
  fast_prices: null,
  tiers: [],
}

function mockClipboard(writeText: ReturnType<typeof vi.fn>) {
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: { writeText },
  })
}

describe('ModelSquareTable', () => {
  it('renders stable desktop columns and keeps the model-name column sticky', () => {
    const wrapper = mount(ModelSquareTable, {
      props: { items: [item], loading: false, loadingMore: false, hasMore: false },
      global: { stubs: { Icon: true, ModelSquarePriceCell: true } },
    })

    expect(wrapper.text()).toContain('modelSquare.columns.input')
    expect(wrapper.text()).toContain('modelSquare.columns.output')
    expect(wrapper.text()).toContain('modelSquare.columns.cacheRead')
    expect(wrapper.get('[role="columnheader"]').classes()).toContain('sticky')
  })

  it('renders a mobile vertical disclosure list without horizontal scrolling', () => {
    const wrapper = mount(ModelSquareTable, {
      props: { items: [item], loading: false, loadingMore: false, hasMore: false },
      global: { stubs: { Icon: true, ModelSquarePriceCell: true } },
    })

    const mobile = wrapper.get('[data-testid="model-square-mobile-list"]')
    expect(mobile.classes()).toContain('overflow-x-hidden')
    expect(mobile.find('details').exists()).toBe(true)
    expect(mobile.text()).toContain('gpt-5.5')
    expect(mobile.text()).toContain('modelSquare.columns.input')
  })

  it('renders Fast details and keeps image or per-request prices in the billing column', () => {
    const enriched: ModelSquareModel = {
      ...item,
      billing_mode: 'image',
      prices: { ...item.prices, image_output: inputPrice },
      fast_prices: { input: inputPrice, output: null, cache_read: null, cache_write_5m: null, cache_write_1h: null },
      tiers: [],
    }
    const wrapper = mount(ModelSquareTable, {
      props: { items: [enriched], loading: false, loadingMore: false, hasMore: false },
      global: { stubs: { Icon: true, ModelSquarePriceCell: true } },
    })

    expect(wrapper.text()).toContain('modelSquare.viewFast')
    expect(wrapper.text()).toContain('modelSquare.columns.imageOutput')
    expect(wrapper.text()).not.toContain('modelSquare.viewTiers')
  })

  it('renders each tier inside its corresponding desktop and mobile price column', () => {
    const tiered: ModelSquareModel = {
      ...item,
      name: 'minimax-m3',
      prices: {
        input: null,
        output: null,
        cache_read: null,
        cache_write_5m: null,
        cache_write_1h: null,
      },
      tiers: [
        {
          min_tokens: 0,
          max_tokens: 512000,
          sort_order: 0,
          input: { ...inputPrice, original: '2.1', multiplier_price: '1.68' },
          output: { ...inputPrice, original: '8.4', multiplier_price: '6.72' },
          cache_read: { ...inputPrice, original: '0.42', multiplier_price: '0.336', unit: 'per_1m_cache_tokens' },
          cache_write: { ...inputPrice, original: '2.6', multiplier_price: '2.08', unit: 'per_1m_cache_tokens' },
          per_request: null,
        },
        {
          min_tokens: 512000,
          max_tokens: null,
          sort_order: 1,
          input: { ...inputPrice, original: '4.2', multiplier_price: '3.36' },
          output: { ...inputPrice, original: '16.8', multiplier_price: '13.44' },
          cache_read: { ...inputPrice, original: '0.84', multiplier_price: '0.672', unit: 'per_1m_cache_tokens' },
          cache_write: { ...inputPrice, original: '2.625', multiplier_price: '2.1', unit: 'per_1m_cache_tokens' },
          per_request: null,
        },
      ],
    }
    const wrapper = mount(ModelSquareTable, {
      props: { items: [tiered], loading: false, loadingMore: false, hasMore: false },
      global: { stubs: { Icon: true } },
    })

    const desktop = wrapper.get('[data-testid="model-square-desktop-list"]')
    expect(desktop.find('[data-testid="model-square-desktop-tier-cell"]').exists()).toBe(false)
    expect(desktop.text()).not.toContain('modelSquare.viewTiers')

    const desktopInput = desktop.get('[data-testid="model-square-desktop-input-cell"]')
    expect(desktopInput.findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
    expect(desktopInput.text()).toContain('0 ≤ modelSquare.tokens < 512,000')
    expect(desktopInput.text()).toContain('modelSquare.tokens ≥ 512,000')
    expect(desktopInput.text()).toContain('$1.68')
    expect(desktopInput.text()).toContain('$3.36')
    expect(desktopInput.text()).not.toContain('$6.72')

    const desktopOutput = desktop.get('[data-testid="model-square-desktop-output-cell"]')
    expect(desktopOutput.findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
    expect(desktopOutput.text()).toContain('$6.72')
    expect(desktopOutput.text()).toContain('$13.44')

    const desktopCacheRead = desktop.get('[data-testid="model-square-desktop-cache_read-cell"]')
    expect(desktopCacheRead.findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
    expect(desktopCacheRead.text()).toContain('$0.336')
    expect(desktopCacheRead.text()).toContain('$0.672')

    const desktopCacheWrite = desktop.get('[data-testid="model-square-desktop-cache_write-cell"]')
    expect(desktopCacheWrite.findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
    expect(desktopCacheWrite.text()).toContain('$2.08')
    expect(desktopCacheWrite.text()).toContain('$2.1')

    const mobile = wrapper.get('[data-testid="model-square-mobile-list"]')
    expect(mobile.find('[data-testid="model-square-mobile-tier-list"]').exists()).toBe(false)
    expect(mobile.text()).not.toContain('modelSquare.columns.tiers')
    expect(mobile.get('[data-testid="model-square-mobile-input-prices"]').findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
    expect(mobile.get('[data-testid="model-square-mobile-output-prices"]').findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
    expect(mobile.get('[data-testid="model-square-mobile-cache_read-prices"]').findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
    expect(mobile.get('[data-testid="model-square-mobile-cache_write-prices"]').findAll('[data-testid="model-square-tier-price"]')).toHaveLength(2)
  })

  it('copies the model name and emits only copied after a successful clipboard write', async () => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    mockClipboard(writeText)
    const wrapper = mount(ModelSquareTable, {
      props: { items: [item], loading: false, loadingMore: false, hasMore: false },
      global: { stubs: { Icon: true, ModelSquarePriceCell: true } },
    })

    await wrapper.get('button[aria-label="modelSquare.copyModel"]').trigger('click')
    await flushPromises()

    expect(writeText).toHaveBeenCalledWith('gpt-5.5')
    expect(wrapper.emitted('copied')).toEqual([['gpt-5.5']])
    expect(wrapper.emitted('copy-failed')).toBeUndefined()
  })

  it('emits copy-failed without an unhandled rejection when clipboard write fails', async () => {
    const writeText = vi.fn().mockRejectedValue(new Error('synthetic clipboard denied'))
    mockClipboard(writeText)
    const wrapper = mount(ModelSquareTable, {
      props: { items: [item], loading: false, loadingMore: false, hasMore: false },
      global: { stubs: { Icon: true, ModelSquarePriceCell: true } },
    })
    const unhandledRejection = vi.fn()
    process.on('unhandledRejection', unhandledRejection)

    try {
      await wrapper.get('button[aria-label="modelSquare.copyModel"]').trigger('click')
      await flushPromises()

      expect(writeText).toHaveBeenCalledWith('gpt-5.5')
      expect(wrapper.emitted('copy-failed')).toEqual([['gpt-5.5']])
      expect(wrapper.emitted('copied')).toBeUndefined()
      expect(unhandledRejection).not.toHaveBeenCalled()
    } finally {
      process.off('unhandledRejection', unhandledRejection)
    }
  })

  it('requests the next page when scrolling within 300px of the bottom', async () => {
    const wrapper = mount(ModelSquareTable, {
      props: { items: [item], loading: false, loadingMore: false, hasMore: true },
      global: { stubs: { Icon: true, ModelSquarePriceCell: true } },
    })
    const scroller = wrapper.get('[data-testid="model-square-desktop-list"]')
    Object.defineProperties(scroller.element, {
      scrollHeight: { value: 1000 },
      scrollTop: { value: 550, writable: true },
      clientHeight: { value: 200 },
    })

    await scroller.trigger('scroll')

    expect(wrapper.emitted('loadMore')).toHaveLength(1)
  })

  describe('independent video multiplier pricing', () => {
    function makeVideoModels(videoMultiplierPrice: (base: number) => string): ModelSquareModel[] {
      return [
        {
          name: 'grok-imagine-video',
          billing_mode: 'video',
          prices: {
            input: null,
            output: null,
            cache_read: null,
            cache_write_5m: null,
            cache_write_1h: null,
            per_second: { original: '0.02000000', multiplier_price: videoMultiplierPrice(0.02), unit: 'per_second' },
          },
          fast_prices: null,
          tiers: [],
        },
        {
          name: 'grok-imagine-video-1.5',
          billing_mode: 'per_second',
          prices: {
            input: null,
            output: null,
            cache_read: null,
            cache_write_5m: null,
            cache_write_1h: null,
          },
          fast_prices: null,
          tiers: [
            {
              min_tokens: 0,
              max_tokens: null,
              tier_label: '480p',
              sort_order: 0,
              input: null,
              output: null,
              cache_read: null,
              cache_write: null,
              per_request: { original: '0.03000000', multiplier_price: videoMultiplierPrice(0.03), unit: 'per_second' },
            },
            {
              min_tokens: 0,
              max_tokens: null,
              tier_label: '720p',
              sort_order: 1,
              input: null,
              output: null,
              cache_read: null,
              cache_write: null,
              per_request: { original: '0.04000000', multiplier_price: videoMultiplierPrice(0.04), unit: 'per_second' },
            },
            {
              min_tokens: 0,
              max_tokens: null,
              tier_label: '1080p',
              sort_order: 2,
              input: null,
              output: null,
              cache_read: null,
              cache_write: null,
              per_request: { original: '0.06000000', multiplier_price: videoMultiplierPrice(0.06), unit: 'per_second' },
            },
          ],
        },
        {
          name: 'grok-imagine-image',
          billing_mode: 'image',
          prices: {
            input: null,
            output: null,
            cache_read: null,
            cache_write_5m: null,
            cache_write_1h: null,
            per_request: { original: '0.15000000', multiplier_price: '1.35000000', unit: 'per_image' },
          },
          fast_prices: null,
          tiers: [],
        },
      ]
    }

    it('renders independent video badge only on video rows and shows all resolution tiers under per_second without image leakage', () => {
      const items = makeVideoModels(base => (base * 0.5).toFixed(8))
      const wrapper = mount(ModelSquareTable, {
        props: {
          items,
          loading: false,
          loadingMore: false,
          hasMore: false,
          platform: 'grok',
          videoRateIndependent: true,
          videoRateMultiplier: 0.5,
        },
        global: { stubs: { Icon: true } },
      })

      const desktop = wrapper.get('[data-testid="model-square-desktop-list"]')
      const desktopBadges = desktop.findAll('[data-testid="model-square-row-video-multiplier"]')
      expect(desktopBadges).toHaveLength(2)
      desktopBadges.forEach(badge => expect(badge.text()).toBe('modelSquare.videoIndependentMultiplier:0.50'))

      const desktopText = desktop.text()
      expect(desktopText).toContain('480p')
      expect(desktopText).toContain('720p')
      expect(desktopText).toContain('1080p')
      expect(desktopText).not.toContain('480p · modelSquare.tokens ≥ 0')
      expect(desktopText).toContain('$0.01')
      expect(desktopText).toContain('$0.015')
      expect(desktopText).toContain('$0.02')
      expect(desktopText).toContain('$0.03')
      // Image row keeps its independent image rate price (0.15 * 9 = 1.35)
      expect(desktopText).toContain('$1.35')

      // Check video resolution tiers are grouped under perSecond rather than perRequest
      const tieredDesktopRow = desktop.findAll('[role="row"]').find(row => row.text().includes('grok-imagine-video-1.5'))
      expect(tieredDesktopRow).toBeDefined()
      expect(tieredDesktopRow?.text()).toContain('modelSquare.columns.perSecond')
      expect(tieredDesktopRow?.text()).not.toContain('modelSquare.columns.perRequest')
      expect(tieredDesktopRow?.findAll('[data-testid="model-square-tier-price"]')).toHaveLength(3)

      const mobile = wrapper.get('[data-testid="model-square-mobile-list"]')
      expect(mobile.findAll('[data-testid="model-square-mobile-row-video-multiplier"]')).toHaveLength(2)
      const tieredMobileCard = mobile.findAll('details').find(card => card.text().includes('grok-imagine-video-1.5'))
      expect(tieredMobileCard?.text()).toContain('$0.015000')
      expect(tieredMobileCard?.text()).toContain('modelSquare.columns.perSecond')
      expect(tieredMobileCard?.text()).not.toContain('modelSquare.columns.perRequest')
    })

    it.each([
      { name: 'zero multiplier', rate: 0 },
      { name: 'negative multiplier clamped to 0', rate: -2 },
    ])('displays 0.00x badge and free prices for $name', ({ rate }) => {
      const items = makeVideoModels(() => '0.00000000')
      const wrapper = mount(ModelSquareTable, {
        props: {
          items,
          loading: false,
          loadingMore: false,
          hasMore: false,
          platform: 'grok',
          videoRateIndependent: true,
          videoRateMultiplier: rate,
        },
        global: { stubs: { Icon: true } },
      })

      const desktop = wrapper.get('[data-testid="model-square-desktop-list"]')
      const badges = desktop.findAll('[data-testid="model-square-row-video-multiplier"]')
      expect(badges).toHaveLength(2)
      badges.forEach(badge => expect(badge.text()).toBe('modelSquare.videoIndependentMultiplier:0.00'))

      const tieredDesktopRow = desktop.findAll('[role="row"]').find(row => row.text().includes('grok-imagine-video-1.5'))
      expect(tieredDesktopRow?.findAll('[data-testid="model-square-tier-price"]')).toHaveLength(3)
      expect(tieredDesktopRow?.text()).toContain('modelSquare.free')
      expect(tieredDesktopRow?.text()).toContain('$0.03')
      expect(tieredDesktopRow?.text()).toContain('$0.04')
      expect(tieredDesktopRow?.text()).toContain('$0.06')
    })

    it('hides independent video badge when disabled and preserves server-computed fallback prices', () => {
      const items = makeVideoModels(base => (base * 1.1).toFixed(8))
      const wrapper = mount(ModelSquareTable, {
        props: {
          items,
          loading: false,
          loadingMore: false,
          hasMore: false,
          platform: 'grok',
          videoRateIndependent: false,
          videoRateMultiplier: 0.5,
        },
        global: { stubs: { Icon: true } },
      })

      expect(wrapper.findAll('[data-testid="model-square-row-video-multiplier"]')).toHaveLength(0)
      expect(wrapper.findAll('[data-testid="model-square-mobile-row-video-multiplier"]')).toHaveLength(0)
      const desktop = wrapper.get('[data-testid="model-square-desktop-list"]')
      expect(desktop.text()).toContain('$0.022')
      expect(desktop.text()).toContain('$0.033')
      expect(desktop.text()).toContain('$0.044')
      expect(desktop.text()).toContain('$0.066')
    })

    it('matches Seedance backend contract by ignoring independent video multiplier badge and keeping server group-rate prices', () => {
      const seedanceItems: ModelSquareModel[] = [
        {
          name: 'seedance-2.0-720',
          billing_mode: 'per_second',
          prices: {
            input: null,
            output: null,
            cache_read: null,
            cache_write_5m: null,
            cache_write_1h: null,
            per_second: { original: '0.02800000', multiplier_price: '0.03360000', unit: 'per_second' },
          },
          fast_prices: null,
          tiers: [],
        },
      ]
      const wrapper = mount(ModelSquareTable, {
        props: {
          items: seedanceItems,
          loading: false,
          loadingMore: false,
          hasMore: false,
          platform: 'seedace',
          videoRateIndependent: true,
          videoRateMultiplier: 0.5,
        },
        global: { stubs: { Icon: true } },
      })

      expect(wrapper.findAll('[data-testid="model-square-row-video-multiplier"]')).toHaveLength(0)
      expect(wrapper.findAll('[data-testid="model-square-mobile-row-video-multiplier"]')).toHaveLength(0)
      expect(wrapper.get('[data-testid="model-square-desktop-list"]').text()).toContain('$0.0336')
    })
  })
})
