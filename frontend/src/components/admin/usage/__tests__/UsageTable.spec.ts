import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'

import UsageTable from '../UsageTable.vue'

const messages: Record<string, string> = {
  'usage.outputTps': 'Output TPS',
  'usage.outputTpsHint': 'Output tokens ÷ total request duration',
  'usage.costDetails': 'Cost Breakdown',
  'admin.usage.inputCost': 'Input Cost',
  'admin.usage.outputCost': 'Output Cost',
  'admin.usage.cacheCreationCost': 'Cache Creation Cost',
  'admin.usage.cacheReadCost': 'Cache Read Cost',
  'usage.inputTokenPrice': 'Input price',
  'usage.outputTokenPrice': 'Output price',
  'usage.perMillionTokens': '/ 1M tokens',
  'usage.serviceTier': 'Service tier',
  'usage.serviceTierPriority': 'Fast',
  'usage.serviceTierFlex': 'Flex',
  'usage.serviceTierStandard': 'Standard',
  'usage.rate': 'Rate',
  'usage.accountMultiplier': 'Account rate',
  'usage.original': 'Original',
  'usage.userBilled': 'User billed',
  'usage.accountBilled': 'Account billed',
  'usage.imageUnit': ' images',
  'usage.imageCount': 'Image count',
  'usage.imageBillingSize': 'Billing size',
  'usage.imageInputSize': 'Input size',
  'usage.imageOutputSize': 'Output size',
  'usage.imageSizeSource': 'Size source',
  'usage.imageSizeBreakdown': 'Size breakdown',
  'usage.imageSizeSourceOutput': 'Upstream output',
  'usage.imageSizeSourceInput': 'Request input',
  'usage.imageSizeSourceDefault': 'Default billing tier',
  'usage.imageSizeSourceLegacy': 'Legacy record',
  'usage.imageSizeSourceMissing': 'Not recorded',
  'usage.imageSizeNotRecorded': 'not recorded',
  'usage.imageSizeLegacyUnstandardized': 'legacy unstandardized',
  'usage.imageSizeUnknown': 'unknown',
  'usage.imageUnitPrice': 'Per-image price',
  'usage.imageTotalPrice': 'Image total price',
  'admin.usage.billingModeToken': 'Token',
  'admin.usage.billingModePerRequest': 'Per request',
  'admin.usage.billingModeImage': 'Image',
  'usage.nativeCompactionV2': 'Compaction',
  'usage.stream': 'Stream',
  'usage.ws': 'WS',
  'usage.sync': 'Sync',
  'usage.cyberBlocked': 'Cyber blocked',
  'usage.live': 'Live',
  'usage.unknown': 'Unknown',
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

const copyToClipboardMock = vi.hoisted(() => vi.fn().mockResolvedValue(true))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard: copyToClipboardMock }),
}))

const DataTableStub = {
  props: ['data'],
  template: `
    <div>
      <div v-for="row in data" :key="row.request_id">
        <slot name="cell-stream" :row="row" />
        <slot name="cell-model" :row="row" :value="row.model" />
        <slot name="cell-billing_mode" :row="row" />
        <slot name="cell-tokens" :row="row" />
        <slot name="cell-cost" :row="row" />
        <slot name="cell-latency_health" :row="row" />
        <slot name="cell-request_id" :row="row" />
        <slot name="cell-ip_address" :row="row" />
      </div>
    </div>
  `,
}

const baseImageRow = {
  request_id: 'req-admin-image',
  model: 'gpt-image-2',
  actual_cost: 0.4,
  total_cost: 0.4,
  account_rate_multiplier: 1,
  rate_multiplier: 1,
  service_tier: null,
  input_cost: 0,
  output_cost: 0,
  cache_creation_cost: 0,
  cache_read_cost: 0,
  input_tokens: 0,
  output_tokens: 0,
  cache_creation_tokens: 0,
  cache_read_tokens: 0,
  cache_creation_5m_tokens: 0,
  cache_creation_1h_tokens: 0,
  cache_ttl_overridden: false,
  billing_mode: 'image',
  image_count: 2,
  image_size: '2K',
  image_input_size: null,
  image_output_size: null,
  image_size_source: null,
  image_size_breakdown: null,
}

describe('admin UsageTable tooltip', () => {
  beforeEach(() => {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      x: 0,
      y: 0,
      top: 20,
      left: 20,
      right: 120,
      bottom: 40,
      width: 100,
      height: 20,
      toJSON: () => ({}),
    } as DOMRect)
  })

  it('shows service tier and billing breakdown in cost tooltip', async () => {
    const row = {
      request_id: 'req-admin-1',
      actual_cost: 0.092883,
      total_cost: 0.092883,
      account_rate_multiplier: 1,
      rate_multiplier: 1,
      service_tier: 'priority',
      input_cost: 0.020285,
      output_cost: 0.00303,
      cache_creation_cost: 0,
      cache_read_cost: 0.069568,
      input_tokens: 4057,
      output_tokens: 101,
    }

    const wrapper = mount(UsageTable, {
      props: {
        data: [row],
        loading: false,
        columns: [],
      },
      global: {
        stubs: {
          DataTable: DataTableStub,
          EmptyState: true,
          Icon: true,
          Teleport: true,
        },
      },
    })

    const tooltipTriggers = wrapper.findAll('.group.relative')
    await tooltipTriggers[tooltipTriggers.length - 1].trigger('mouseenter')
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('Service tier')
    expect(text).toContain('Fast')
    expect(text).toContain('Rate')
    expect(text).toContain('1.00x')
    expect(text).toContain('Account rate')
    expect(text).toContain('User billed')
    expect(text).toContain('Account billed')
    expect(text).toContain('$0.092883')
    expect(text).toContain('$5.0000 / 1M tokens')
    expect(text).toContain('$30.0000 / 1M tokens')
    expect(text).toContain('$0.069568')
  })

  it('shows requested and upstream models separately for admin rows', () => {
    const row = {
      request_id: 'req-admin-model-1',
      model: 'claude-sonnet-4',
      upstream_model: 'claude-sonnet-4-20250514',
      actual_cost: 0,
      total_cost: 0,
      account_rate_multiplier: 1,
      rate_multiplier: 1,
      input_cost: 0,
      output_cost: 0,
      cache_creation_cost: 0,
      cache_read_cost: 0,
      input_tokens: 0,
      output_tokens: 0,
    }

    const wrapper = mount(UsageTable, {
      props: {
        data: [row],
        loading: false,
        columns: [],
      },
      global: {
        stubs: {
          DataTable: DataTableStub,
          EmptyState: true,
          Icon: true,
          Teleport: true,
        },
      },
    })

    const text = wrapper.text()
    expect(text).toContain('claude-sonnet-4')
    expect(text).toContain('claude-sonnet-4-20250514')
  })

  it('respects explicit token billing for rows that generated images', async () => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [
          {
            ...baseImageRow,
            request_id: 'req-admin-image-token',
            billing_mode: 'token',
            input_tokens: 1671,
            output_tokens: 383,
            image_output_tokens: 383,
            input_cost: 0.008355,
            output_cost: 0,
            image_output_cost: 0.01149,
            total_cost: 0.019845,
            actual_cost: 0.019845,
          },
        ],
        loading: false,
        columns: [],
      },
      global: {
        stubs: {
          DataTable: DataTableStub,
          EmptyState: true,
          Icon: true,
          Teleport: true,
        },
      },
    })

    expect(wrapper.text()).toContain('Token')
    expect(wrapper.text()).not.toContain('2 images')

    const tooltipTriggers = wrapper.findAll('.group.relative')
    await tooltipTriggers[tooltipTriggers.length - 1].trigger('mouseenter')
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('$30.0000 / 1M tokens')
    expect(text).not.toContain('Per-image price')
  })

  it.each([
    {
      name: 'defaulted row',
      row: {
        ...baseImageRow,
        request_id: 'req-admin-default-image',
        image_size: '2K',
        image_input_size: 'auto',
        image_output_size: null,
        image_size_source: 'default',
      },
      expected: ['2K', 'Default billing tier', 'auto', 'unknown'],
    },
    {
      name: 'output-sourced row',
      row: {
        ...baseImageRow,
        request_id: 'req-admin-output-image',
        image_size: '4K',
        image_input_size: '1024x1024',
        image_output_size: '3840x2160',
        image_size_source: 'output',
        image_size_breakdown: { '4K': 1 },
      },
      expected: ['4K', 'Upstream output', '1024x1024', '3840x2160', '4K x 1'],
    },
    {
      name: 'input-sourced row',
      row: {
        ...baseImageRow,
        request_id: 'req-admin-input-image',
        image_size: '1K',
        image_input_size: '1024x1024',
        image_output_size: null,
        image_size_source: 'input',
      },
      expected: ['1K', 'Request input', '1024x1024', 'unknown'],
    },
    {
      name: 'legacy unstandardized row',
      row: {
        ...baseImageRow,
        request_id: 'req-admin-legacy-unstandardized-image',
        image_size: '512x512',
        image_input_size: null,
        image_output_size: null,
        image_size_source: null,
      },
      expected: ['legacy unstandardized: 512x512', 'Legacy record', 'unknown'],
    },
  ])('shows image usage metadata for $name', async ({ row, expected }) => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [row],
        loading: false,
        columns: [],
      },
      global: {
        stubs: {
          DataTable: DataTableStub,
          EmptyState: true,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await wrapper.find('.group.relative').trigger('mouseenter')
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('Image count')
    expect(text).toContain('Billing size')
    expect(text).toContain('Size source')
    expect(text).toContain('Input size')
    expect(text).toContain('Output size')
    expect(text).toContain('Per-image price')
    expect(text).toContain('Image total price')
    for (const value of expected) {
      expect(text).toContain(value)
    }
  })

  it('displays historical image rows with missing billing_mode as image usage without a 2K fallback', async () => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [
          {
            ...baseImageRow,
            request_id: 'req-admin-legacy-missing-image',
            billing_mode: null,
            image_size: null,
            image_input_size: null,
            image_output_size: null,
            image_size_source: null,
            image_size_breakdown: null,
          },
        ],
        loading: false,
        columns: [],
      },
      global: {
        stubs: {
          DataTable: DataTableStub,
          EmptyState: true,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await wrapper.find('.group.relative').trigger('mouseenter')
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('Image')
    expect(text).toContain('Image count')
    expect(text).toContain('Per-image price')
    expect(text).toContain('not recorded')
    expect(text).not.toContain('(2K)')
  })
})

describe('admin UsageTable 8-decimal display (V03-AC01)', () => {
  it('renders the quantized actual cost with 8 decimals', () => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [
          {
            request_id: 'req-admin-8dp',
            model: 'gemini-2.5-pro',
            actual_cost: 0.00007813,
            total_cost: 0.00007813,
            account_rate_multiplier: 1,
            rate_multiplier: 1.25,
            input_cost: 0.0000125,
            output_cost: 0.00005,
            cache_creation_cost: 0,
            cache_read_cost: 0,
            input_tokens: 10,
            output_tokens: 5,
          },
        ],
        loading: false,
        columns: [],
      },
      global: {
        stubs: {
          DataTable: DataTableStub,
          EmptyState: true,
          Icon: true,
          Teleport: true,
        },
      },
    })

    expect(wrapper.text()).toContain('$0.00007813')
    expect(wrapper.text()).not.toMatch(/\$0\.000078(?!\d)/)
  })

  it.each(['token', 'image', 'per_request'])('keeps eight decimal places in %s cost details', async (billingMode) => {
    const row = {
      ...baseImageRow,
      request_id: `req-admin-8dp-${billingMode}`,
      billing_mode: billingMode,
      image_count: billingMode === 'image' ? 2 : 0,
      input_cost: 0.00000001,
      image_input_cost: 0.00000002,
      output_cost: 0.00000003,
      image_output_cost: 0.00000004,
      cache_creation_cost: 0.00000005,
      cache_read_cost: 0.00000006,
      total_cost: 0.00000022,
      actual_cost: 0.00000042,
      account_stats_cost: 0.00000012,
      account_rate_multiplier: 1.5,
    }
    const wrapper = mount(UsageTable, {
      props: { data: [row], loading: false, columns: [] },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    const triggers = wrapper.findAll('.group.relative')
    await triggers[triggers.length - 1].trigger('mouseenter')
    await nextTick()
    const amounts = wrapper.get('.fixed').findAll('span').map(span => span.text())
    expect(amounts).toEqual(expect.arrayContaining([
      '$0.00000001',
      '$0.00000002',
      '$0.00000007',
      '$0.00000005',
      '$0.00000006',
      '$0.00000022',
      '$0.00000042',
      '$0.00000018',
    ]))
    if (billingMode === 'image') expect(amounts).toContain('$0.00000011')
    wrapper.unmount()
  })

  it('uses eight decimal places for missing or invalid cost values', async () => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [{
          ...baseImageRow,
          billing_mode: 'per_request',
          image_count: 0,
          total_cost: undefined,
          actual_cost: Number.NaN,
          account_stats_cost: undefined,
        }],
        loading: false,
        columns: [],
      },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    const triggers = wrapper.findAll('.group.relative')
    await triggers[triggers.length - 1].trigger('mouseenter')
    await nextTick()
    const amounts = wrapper.get('.fixed').findAll('span').map(span => span.text()).filter(text => text.startsWith('$'))
    expect(amounts).toEqual(['$0.00000000', '$0.00000000', '$0.00000000', '$0.00000000'])
    wrapper.unmount()
  })

  it('shows output TPS in the latency cell using total duration by default', () => {
    const baseRow = {
      ...baseImageRow,
      image_count: 0,
      image_output_tokens: 0,
      billing_mode: 'token',
      output_tokens: 1000,
      duration_ms: 20_000,
      first_token_ms: 10_000,
    }
    const wrapper = mount(UsageTable, {
      props: {
        data: [
          baseRow,
          { ...baseRow, request_id: 'no-duration', duration_ms: null },
          { ...baseRow, request_id: 'image', image_count: 1 },
        ],
        loading: false,
        columns: [{ key: 'latency_health', label: 'Latency' }],
      },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    expect(wrapper.findAll('[data-testid="output-tps"]').map(cell => cell.text())).toEqual(['50.0 tok/s', '—', '—'])
    expect(wrapper.text()).toContain('Output TPS')
    wrapper.unmount()
  })
})

describe('admin UsageTable native compaction badge', () => {
  const mountRow = (nativeCompactionV2: boolean) => mount(UsageTable, {
    props: {
      data: [{
        ...baseImageRow,
        request_id: 'req-native-compaction',
        request_type: 'stream',
        stream: true,
        native_compaction_v2: nativeCompactionV2,
      }],
      loading: false,
      columns: [],
    },
    global: {
      stubs: {
        DataTable: DataTableStub,
        EmptyState: true,
        Icon: true,
        Teleport: true,
      },
    },
  })

  it('renders the compaction badge independently of the transport request type', () => {
    const wrapper = mountRow(true)
    expect(wrapper.find('[data-testid="request-type-badge"]').text()).toBe('Stream')
    expect(wrapper.find('[data-testid="native-compaction-badge"]').text()).toBe('Compaction')
  })

  it('omits the compaction badge for ordinary responses', () => {
    const wrapper = mountRow(false)
    expect(wrapper.find('[data-testid="native-compaction-badge"]').exists()).toBe(false)
  })
})

describe('admin UsageTable image_output_tokens breakdown (AC79)', () => {
  it('displays image_output_tokens separately from text output tokens and shows image output cost/price', async () => {
    const row = {
      ...baseImageRow,
      request_id: 'req-admin-img-out',
      billing_mode: 'token',
      input_tokens: 1000,
      output_tokens: 1500,
      image_output_tokens: 1000,
      input_cost: 0.01,
      output_cost: 0.01,
      image_output_cost: 0.03,
      total_cost: 0.05,
      actual_cost: 0.05,
      image_count: 1,
      image_size: '1K',
    }
    const wrapper = mount(UsageTable, {
      props: {
        data: [row as any],
        columns: [
          { key: 'tokens', label: 'Tokens' },
          { key: 'cost', label: 'Cost' },
        ],
      },
      global: {
        stubs: {
          DataTable: DataTableStub,
          Icon: true,
          EmptyState: true,
          Teleport: true,
        },
      },
    })

    expect(wrapper.text()).toContain('1,000')
    const setupState = (wrapper.vm as any).$?.setupState
    setupState.tokenTooltipData = row
    setupState.tokenTooltipVisible = true
    setupState.tooltipData = row
    setupState.tooltipVisible = true
    await wrapper.vm.$nextTick()

    const text = wrapper.text()
    expect(text).toContain('usage.imageOutputTokens')
    expect(text).toContain('500')
    expect(text).toContain('usage.imageOutputCost')
    expect(text).toContain('$0.03000000')
    expect(text).toContain('usage.imageOutputTokenPrice')
    expect(text).toContain('$30.0000 / 1M tokens')
    wrapper.unmount()
  })
})

describe('admin UsageTable V10 long-context, request ID copy, 0-multiplier, and IP geo gate', () => {
  it('shows long-context badge strictly from long_context_billing_applied without x2 text', () => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [
          { ...baseImageRow, request_id: 'lc-true', model: 'claude-sonnet-4-5', long_context_billing_applied: true },
          { ...baseImageRow, request_id: 'lc-false', model: 'claude-sonnet-4-5', long_context_billing_applied: false },
          { ...baseImageRow, request_id: 'lc-missing', model: 'claude-sonnet-4-5' },
        ] as any,
        columns: [],
      },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    const badges = wrapper.findAll('[data-testid="usage-long-context-badge"]')
    expect(badges).toHaveLength(1)
    expect(badges[0].text()).toBe('admin.usage.longContext')
    expect(badges[0].attributes('title')).toBe('admin.usage.longContextPricingTooltip')
    expect(wrapper.text()).not.toContain('x2')
  })

  it('copies request_id via dedicated copy button', async () => {
    copyToClipboardMock.mockClear()
    const wrapper = mount(UsageTable, {
      props: {
        data: [{ ...baseImageRow, request_id: 'req-copy-123' }] as any,
        columns: [],
      },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    await wrapper.get('[data-testid="copy-request-id-btn"]').trigger('click')
    expect(copyToClipboardMock).toHaveBeenCalledWith('req-copy-123')
  })

  it('preserves 0 rate multiplier instead of falling back to 1x', async () => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [{ ...baseImageRow, request_id: 'zero-mult', rate_multiplier: 0 }] as any,
        columns: [],
      },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    const triggers = wrapper.findAll('.group.relative')
    await triggers[triggers.length - 1].trigger('mouseenter')
    await nextTick()
    expect(wrapper.text()).toContain('0.0x')
    expect(wrapper.text()).not.toContain('Rate1.00x')
  })

  it('hides IP geo lookup button when ipGeoEnabled is false', () => {
    const fetchSpy = vi.spyOn(globalThis, 'fetch')
    fetchSpy.mockClear()
    const wrapper = mount(UsageTable, {
      props: {
        data: [{ ...baseImageRow, request_id: 'ip-off', ip_address: '8.8.8.8' }] as any,
        columns: [],
        ipGeoEnabled: false,
      },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    expect(wrapper.find('[data-testid="ip-geo-fetch"]').exists()).toBe(false)
    expect(fetchSpy).not.toHaveBeenCalled()
    fetchSpy.mockRestore()
  })

  it('renders both Live and Cyber blocked request type badges', () => {
    const wrapper = mount(UsageTable, {
      props: {
        data: [
          { ...baseImageRow, id: 101, request_id: 'live-1', request_type: 'live', stream: false },
          { ...baseImageRow, id: 102, request_id: 'cyber-1', request_type: 'cyber_blocked', stream: true },
        ] as any,
        columns: [],
      },
      global: { stubs: { DataTable: DataTableStub, EmptyState: true, Icon: true, Teleport: true } },
    })
    expect(wrapper.text()).toContain('Live')
    expect(wrapper.text()).toContain('Cyber blocked')
  })
})
