import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'

import UsageView from '../UsageView.vue'

const {
  query,
  getStatsByDateRange,
  listErrors,
  getErrorDetail,
  getDashboardSnapshotV2,
  list,
  showError,
  showWarning,
  showSuccess,
  showInfo,
  publicSettingsState,
} = vi.hoisted(() => ({
  query: vi.fn(),
  getStatsByDateRange: vi.fn(),
  listErrors: vi.fn(),
  getErrorDetail: vi.fn(),
  getDashboardSnapshotV2: vi.fn(),
  list: vi.fn(),
  showError: vi.fn(),
  showWarning: vi.fn(),
  showSuccess: vi.fn(),
  showInfo: vi.fn(),
  publicSettingsState: { value: null as Record<string, unknown> | null },
}))

const messages: Record<string, string> = {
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
  'usage.original': 'Original',
  'usage.billed': 'Billed',
  'usage.allApiKeys': 'All API Keys',
  'usage.apiKeyFilter': 'API Key',
  'usage.model': 'Model',
  'usage.reasoningEffort': 'Reasoning Effort',
  'usage.type': 'Type',
  'usage.tokens': 'Tokens',
  'usage.cost': 'Cost',
  'usage.firstToken': 'First Token',
  'usage.duration': 'Duration',
  'usage.time': 'Time',
  'usage.userAgent': 'User Agent',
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
}

vi.mock('@/api', () => ({
  usageAPI: {
    query,
    getStatsByDateRange,
    listErrors,
    getErrorDetail,
    getDashboardSnapshotV2,
  },
  keysAPI: {
    list,
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showWarning,
    showSuccess,
    showInfo,
    get cachedPublicSettings() {
      return publicSettingsState.value
    },
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => messages[key] ?? key,
    }),
  }
})

const AppLayoutStub = { template: '<div><slot /></div>' }
const TablePageLayoutStub = {
  template: '<div><slot name="actions" /><slot name="filters" /><slot name="table" /><slot /></div>',
}
const DataTableStub = {
  props: ['data'],
  template: `
    <div>
      <div v-for="row in data" :key="row.request_id">
        <slot name="cell-billing_mode" :row="row" />
        <slot name="cell-tokens" :row="row" />
        <slot name="cell-cost" :row="row" />
      </div>
    </div>
  `,
}

describe('user UsageView tooltip', () => {
  beforeEach(() => {
    query.mockReset()
    getStatsByDateRange.mockReset()
    list.mockReset()
    showError.mockReset()
    showWarning.mockReset()
    showSuccess.mockReset()
    showInfo.mockReset()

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

    ;(globalThis as any).ResizeObserver = class {
      observe() {}
      disconnect() {}
    }
  })

  it('shows fast service tier and unit prices in user tooltip', async () => {
    query.mockResolvedValue({
      items: [
        {
          request_id: 'req-user-1',
          actual_cost: 0.092883,
          total_cost: 0.092883,
          rate_multiplier: 1,
          service_tier: 'priority',
          input_cost: 0.020285,
          output_cost: 0.00303,
          cache_creation_cost: 0,
          cache_read_cost: 0.069568,
          input_tokens: 4057,
          output_tokens: 101,
          cache_creation_tokens: 0,
          cache_read_tokens: 278272,
          cache_creation_5m_tokens: 0,
          cache_creation_1h_tokens: 0,
          image_count: 0,
          image_size: null,
          first_token_ms: null,
          duration_ms: 1,
          created_at: '2026-03-08T00:00:00Z',
        },
      ],
      total: 1,
      pages: 1,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 1,
      total_tokens: 100,
      total_cost: 0.1,
      avg_duration_ms: 1,
    })
    list.mockResolvedValue({ items: [] })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await flushPromises()
    await nextTick()

    const setupState = (wrapper.vm as any).$?.setupState
    setupState.tooltipData = {
      request_id: 'req-user-1',
      actual_cost: 0.092883,
      total_cost: 0.092883,
      rate_multiplier: 1,
      service_tier: 'priority',
      input_cost: 0.020285,
      output_cost: 0.00303,
      cache_creation_cost: 0,
      cache_read_cost: 0.069568,
      input_tokens: 4057,
      output_tokens: 101,
    }
    setupState.tooltipVisible = true
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('Service tier')
    expect(text).toContain('Fast')
    expect(text).toContain('Rate')
    expect(text).toContain('1.00x')
    expect(text).toContain('Billed')
    expect(text).toContain('$0.092883')
    expect(text).toContain('$5.0000 / 1M tokens')
    expect(text).toContain('$30.0000 / 1M tokens')
  })

  it('exports csv with input and output unit price columns', async () => {
    const exportedLogs = [
      {
        request_id: 'req-user-export',
        actual_cost: 0.092883,
        total_cost: 0.092883,
        rate_multiplier: 1,
        service_tier: 'priority',
        input_cost: 0.020285,
        output_cost: 0.00303,
        cache_creation_cost: 0.000001,
        cache_read_cost: 0.069568,
        input_tokens: 4057,
        output_tokens: 101,
        cache_creation_tokens: 4,
        cache_read_tokens: 278272,
        cache_creation_5m_tokens: 0,
        cache_creation_1h_tokens: 0,
        image_count: 0,
        image_size: null,
        first_token_ms: 12,
        duration_ms: 345,
        created_at: '2026-03-08T00:00:00Z',
        model: 'gpt-5.4',
        reasoning_effort: null,
        api_key: { name: 'demo-key' },
      },
    ]

    query.mockResolvedValue({
      items: exportedLogs,
      total: 1,
      pages: 1,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 1,
      total_tokens: 100,
      total_cost: 0.1,
      avg_duration_ms: 1,
    })
    list.mockResolvedValue({ items: [] })

    let exportedBlob: Blob | null = null
    const originalCreateObjectURL = window.URL.createObjectURL
    const originalRevokeObjectURL = window.URL.revokeObjectURL
    window.URL.createObjectURL = vi.fn((blob: Blob | MediaSource) => {
      exportedBlob = blob as Blob
      return 'blob:usage-export'
    }) as typeof window.URL.createObjectURL
    window.URL.revokeObjectURL = vi.fn(() => {}) as typeof window.URL.revokeObjectURL
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await flushPromises()

    const setupState = (wrapper.vm as any).$?.setupState
    await setupState.exportToCSV()

    expect(exportedBlob).not.toBeNull()
    const hasSortedExportQuery = query.mock.calls.some((call) => {
      const params = call[0] as Record<string, unknown> | undefined
      const config = call[1]
      return (
        params?.page_size === 1000 &&
        params?.sort_by === 'created_at' &&
        params?.sort_order === 'desc' &&
        config === undefined
      )
    })
    expect(hasSortedExportQuery).toBe(true)
    expect(clickSpy).toHaveBeenCalled()
    expect(showSuccess).toHaveBeenCalled()
    const rawCsv = await new Promise<ArrayBuffer>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(reader.result as ArrayBuffer)
      reader.onerror = () => reject(reader.error)
      reader.readAsArrayBuffer(exportedBlob as Blob)
    })
    const bytes = new Uint8Array(rawCsv)
    expect(Array.from(bytes.slice(0, 3))).toEqual([0xef, 0xbb, 0xbf])
    const csvContent = new TextDecoder('utf-8', { ignoreBOM: true }).decode(bytes)
    expect(csvContent.startsWith('\uFEFF')).toBe(true)
    expect(csvContent).toContain('0.09288300,0.09288300')
    expect(wrapper.find('[data-testid="output-tps"]').exists()).toBe(false)

    window.URL.createObjectURL = originalCreateObjectURL
    window.URL.revokeObjectURL = originalRevokeObjectURL
    clickSpy.mockRestore()
  })

  it('exports historical image rows with image billing mode derived from image_count', async () => {
    const exportedLogs = [
      {
        request_id: 'req-user-export-legacy-image',
        actual_cost: 0.2,
        total_cost: 0.2,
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
        image_count: 1,
        image_size: null,
        billing_mode: null,
        first_token_ms: null,
        duration_ms: 345,
        created_at: '2026-03-08T00:00:00Z',
        model: 'gpt-image-2',
        reasoning_effort: null,
        api_key: { name: 'demo-key' },
      },
    ]

    query.mockResolvedValue({
      items: exportedLogs,
      total: 1,
      pages: 1,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 1,
      total_tokens: 0,
      total_cost: 0.2,
      avg_duration_ms: 1,
    })
    list.mockResolvedValue({ items: [] })

    let exportedBlob: Blob | null = null
    const originalCreateObjectURL = window.URL.createObjectURL
    const originalRevokeObjectURL = window.URL.revokeObjectURL
    window.URL.createObjectURL = vi.fn((blob: Blob | MediaSource) => {
      exportedBlob = blob as Blob
      return 'blob:usage-export'
    }) as typeof window.URL.createObjectURL
    window.URL.revokeObjectURL = vi.fn(() => {}) as typeof window.URL.revokeObjectURL
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await flushPromises()

    const setupState = (wrapper.vm as any).$?.setupState
    await setupState.exportToCSV()

    expect(exportedBlob).not.toBeNull()
    const csv = await new Promise<string>((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(String(reader.result))
      reader.onerror = () => reject(reader.error)
      reader.readAsText(exportedBlob as Blob)
    })
    expect(csv).toContain('Billing Mode')
    expect(csv).toContain('Image')
    expect(csv).not.toContain(',Token,0,0,0,0,')

    window.URL.createObjectURL = originalCreateObjectURL
    window.URL.revokeObjectURL = originalRevokeObjectURL
    clickSpy.mockRestore()
  })

  it('does not display a 2K fallback for historical image rows with missing size', async () => {
    query.mockResolvedValue({
      items: [
        {
          request_id: 'req-user-legacy-missing-image',
          actual_cost: 0.2,
          total_cost: 0.2,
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
          image_count: 1,
          image_size: null,
          image_input_size: null,
          image_output_size: null,
          image_size_source: null,
          image_size_breakdown: null,
          billing_mode: null,
          first_token_ms: null,
          duration_ms: 1,
          created_at: '2026-03-08T00:00:00Z',
          model: 'gpt-image-2',
        },
      ],
      total: 1,
      pages: 1,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 1,
      total_tokens: 0,
      total_cost: 0.2,
      avg_duration_ms: 1,
    })
    list.mockResolvedValue({ items: [] })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await flushPromises()
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('Image')
    expect(text).toContain('not recorded')
    expect(text).not.toContain('(2K)')
  })

  it('respects explicit token billing for rows that generated images', async () => {
    query.mockResolvedValue({
      items: [
        {
          request_id: 'req-user-image-token',
          actual_cost: 0.019845,
          total_cost: 0.019845,
          rate_multiplier: 1,
          service_tier: null,
          input_cost: 0.008355,
          output_cost: 0,
          image_output_cost: 0.01149,
          input_tokens: 1671,
          output_tokens: 383,
          image_output_tokens: 383,
          cache_creation_cost: 0,
          cache_read_cost: 0,
          cache_creation_tokens: 0,
          cache_read_tokens: 0,
          cache_creation_5m_tokens: 0,
          cache_creation_1h_tokens: 0,
          image_count: 1,
          image_size: '2K',
          image_input_size: null,
          image_output_size: '2000x2000',
          image_size_source: 'output',
          image_size_breakdown: { '2K': 1 },
          billing_mode: 'token',
          first_token_ms: null,
          duration_ms: 1,
          created_at: '2026-07-17T00:00:00Z',
          model: 'gpt-image-2',
        },
      ],
      total: 1,
      pages: 1,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 1,
      total_tokens: 2054,
      total_cost: 0.019845,
      avg_duration_ms: 1,
    })
    list.mockResolvedValue({ items: [] })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await flushPromises()
    await nextTick()

    expect(wrapper.text()).toContain('Token')
    expect(wrapper.text()).not.toContain('1 images')

    const tooltipTriggers = wrapper.findAll('.group.relative')
    await tooltipTriggers[tooltipTriggers.length - 1].trigger('mouseenter')
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('$30.0000 / 1M tokens')
    expect(text).not.toContain('Per-image price')
  })

  it('shows image billing metadata in the user cost tooltip', async () => {
    query.mockResolvedValue({
      items: [],
      total: 0,
      pages: 0,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 0,
      total_tokens: 0,
      total_cost: 0,
      avg_duration_ms: 0,
    })
    list.mockResolvedValue({ items: [] })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })

    await flushPromises()

    const setupState = (wrapper.vm as any).$?.setupState
    setupState.tooltipData = {
      request_id: 'req-user-output-image',
      actual_cost: 0.8,
      total_cost: 0.8,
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
      billing_mode: null,
      image_count: 2,
      image_size: '4K',
      image_input_size: '1024x1024',
      image_output_size: '3840x2160',
      image_size_source: 'output',
      image_size_breakdown: { '4K': 2 },
    }
    setupState.tooltipVisible = true
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('Image count')
    expect(text).toContain('Billing size')
    expect(text).toContain('4K')
    expect(text).toContain('Size source')
    expect(text).toContain('Upstream output')
    expect(text).toContain('Input size')
    expect(text).toContain('1024x1024')
    expect(text).toContain('Output size')
    expect(text).toContain('3840x2160')
    expect(text).toContain('4K x 2')
  })

  it('paginates export at 1000 rows/page, preserves filters, exports missing reasoning effort as -, and retries 429 with Retry-After', async () => {
    vi.useFakeTimers()
    const makeRow = (id: string) => ({
      request_id: id,
      actual_cost: 0.00123456,
      total_cost: 0.00234567,
      rate_multiplier: 1,
      service_tier: null,
      input_cost: 0.001,
      output_cost: 0.001,
      cache_creation_cost: 0,
      cache_read_cost: 0,
      input_tokens: 100,
      output_tokens: 50,
      cache_creation_tokens: 0,
      cache_read_tokens: 0,
      cache_creation_5m_tokens: 0,
      cache_creation_1h_tokens: 0,
      image_count: 0,
      image_size: null,
      first_token_ms: 10,
      duration_ms: 100,
      created_at: '2026-03-08T00:00:00Z',
      model: 'gpt-5.4',
      reasoning_effort: null,
      requested_reasoning_effort: null,
      api_key: { name: 'key-1' },
    })

    query
      .mockResolvedValueOnce({ items: [makeRow('init-1')], total: 1500, pages: 75 })
      .mockResolvedValueOnce({ items: [makeRow('p1-1')], total: 1500, pages: 2 })
      .mockRejectedValueOnce({ status: 429, retry_after_seconds: 5, message: 'Too many requests' })
      .mockResolvedValueOnce({ items: [makeRow('p2-1')], total: 1500, pages: 2 })

    getStatsByDateRange.mockResolvedValue({
      total_requests: 1500,
      total_input_tokens: 1000,
      total_output_tokens: 500,
      total_cache_read_tokens: 2500,
      total_cache_creation_tokens: 500,
      total_tokens: 4500,
      total_cost: 1,
      total_actual_cost: 0.5,
      average_duration_ms: 100,
    })
    list.mockResolvedValue({ items: [] })

    let exportedBlob: Blob | null = null
    const originalCreateObjectURL = window.URL.createObjectURL
    const originalRevokeObjectURL = window.URL.revokeObjectURL
    window.URL.createObjectURL = vi.fn((blob: Blob | MediaSource) => {
      exportedBlob = blob as Blob
      return 'blob:usage-export-retry'
    }) as typeof window.URL.createObjectURL
    window.URL.revokeObjectURL = vi.fn(() => {}) as typeof window.URL.revokeObjectURL
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    try {
      const wrapper = mount(UsageView, {
        global: {
          stubs: {
            AppLayout: AppLayoutStub,
            TablePageLayout: TablePageLayoutStub,
            Pagination: true,
            EmptyState: true,
            Select: true,
            DateRangePicker: true,
            DataTable: DataTableStub,
            Icon: true,
            Teleport: true,
          },
        },
      })
      await flushPromises()

      const setupState = (wrapper.vm as any).$?.setupState
      setupState.filters.group_id = 7
      setupState.filters.model = 'gpt-5.4'
      setupState.filters.request_type = 'stream'

      const exportPromise = setupState.exportToCSV()
      await flushPromises()
      expect(showInfo).toHaveBeenCalledWith('usage.exportRateLimited')

      // Mutate filter mid-export — page 2 must reuse snapshot filters
      setupState.filters.model = 'other-model'

      await vi.advanceTimersByTimeAsync(5000)
      await exportPromise
      vi.useRealTimers()

      const exportCalls = query.mock.calls.slice(1).map((c) => c[0])
      expect(exportCalls).toHaveLength(3)
      for (const call of exportCalls) {
        expect(call.page_size).toBe(1000)
        expect(call.group_id).toBe(7)
        expect(call.model).toBe('gpt-5.4')
        expect(call.request_type).toBe('stream')
      }
      expect(exportCalls[0].page).toBe(1)
      expect(exportCalls[1].page).toBe(2)
      expect(exportCalls[2].page).toBe(2)

      const csv = await new Promise<string>((resolve, reject) => {
        const reader = new FileReader()
        reader.onload = () => resolve(String(reader.result))
        reader.onerror = () => reject(reader.error)
        reader.readAsText(exportedBlob as Blob)
      })
      expect(csv).toContain('Reasoning Effort')
      expect(csv).toContain(',gpt-5.4,-,')
      expect(csv).not.toContain('"\'-"')
      expect(csv).toContain('0.00123456,0.00234567')
      expect(showSuccess).toHaveBeenCalled()
    } finally {
      window.URL.createObjectURL = originalCreateObjectURL
      window.URL.revokeObjectURL = originalRevokeObjectURL
      clickSpy.mockRestore()
      vi.useRealTimers()
    }
  })

  it('fails export after exhausting bounded 429 retries', async () => {
    vi.useFakeTimers()
    query
      .mockResolvedValueOnce({ items: [], total: 100, pages: 1 })
      .mockRejectedValue({ status: 429, retry_after_seconds: 1, message: 'rate limited' })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 0,
      total_tokens: 0,
      total_cost: 0,
      average_duration_ms: 0,
    })
    list.mockResolvedValue({ items: [] })

    try {
      const wrapper = mount(UsageView, {
        global: {
          stubs: {
            AppLayout: AppLayoutStub,
            TablePageLayout: TablePageLayoutStub,
            Pagination: true,
            EmptyState: true,
            Select: true,
            DateRangePicker: true,
            DataTable: DataTableStub,
            Icon: true,
            Teleport: true,
          },
        },
      })
      await flushPromises()

      const setupState = (wrapper.vm as any).$?.setupState
      const exportPromise = setupState.exportToCSV()
      for (let i = 0; i < 4; i++) {
        await flushPromises()
        await vi.advanceTimersByTimeAsync(1000)
      }
      await exportPromise

      // 1 initial + 3 retries = 4 export attempts (plus 1 mount query = 5 total)
      expect(query).toHaveBeenCalledTimes(5)
      expect(showError).toHaveBeenCalled()
    } finally {
      vi.useRealTimers()
    }
  })

  it('loads all pages of user API keys for the filter dropdown', async () => {
    query.mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 0,
      total_tokens: 0,
      total_cost: 0,
      average_duration_ms: 0,
    })
    list
      .mockResolvedValueOnce({ items: [{ id: 1, name: 'key-page-1' }], total: 2, pages: 2 })
      .mockResolvedValueOnce({ items: [{ id: 2, name: 'key-page-2' }], total: 2, pages: 2 })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })
    await flushPromises()

    const setupState = (wrapper.vm as any).$?.setupState
    expect(list).toHaveBeenNthCalledWith(1, 1, 100)
    expect(list).toHaveBeenNthCalledWith(2, 2, 100)
    expect(setupState.apiKeys).toEqual([
      { id: 1, name: 'key-page-1' },
      { id: 2, name: 'key-page-2' },
    ])
  })

  it('displays image_output_tokens breakdown and cache hit rate stats using i18n keys', async () => {
    query.mockResolvedValue({
      items: [
        {
          request_id: 'req-img-out',
          actual_cost: 0.05,
          total_cost: 0.05,
          rate_multiplier: 1,
          service_tier: null,
          billing_mode: 'token',
          input_cost: 0.01,
          output_cost: 0.01,
          image_output_cost: 0.03,
          cache_creation_cost: 0,
          cache_read_cost: 0,
          input_tokens: 1000,
          output_tokens: 1500,
          image_output_tokens: 1000,
          cache_creation_tokens: 0,
          cache_read_tokens: 0,
          cache_creation_5m_tokens: 0,
          cache_creation_1h_tokens: 0,
          image_count: 1,
          image_size: '1K',
        },
      ],
      total: 1,
      pages: 1,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 1,
      total_input_tokens: 1000,
      total_output_tokens: 1500,
      total_cache_read_tokens: 3000,
      total_cache_creation_tokens: 1000,
      total_tokens: 6500,
      total_cost: 0.05,
      total_actual_cost: 0.05,
      average_duration_ms: 100,
    })
    list.mockResolvedValue({ items: [] })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
        },
      },
    })
    await flushPromises()

    const cardText = wrapper.text()
    expect(cardText).toContain('usage.cacheHit')
    expect(cardText).toContain('usage.cacheCreate')
    expect(cardText).toContain('usage.cacheHitRate')
    expect(cardText).toContain('60.0%')
    expect(cardText).toContain('1,000')

    const setupState = (wrapper.vm as any).$?.setupState
    const row = setupState.usageLogs[0]
    setupState.tokenTooltipData = row
    setupState.tokenTooltipVisible = true
    setupState.tooltipData = row
    setupState.tooltipVisible = true
    await nextTick()

    const text = wrapper.text()
    expect(text).toContain('usage.imageOutputTokens')
    expect(text).toContain('500')
    expect(text).toContain('usage.imageOutputCost')
    expect(text).toContain('$0.03000000')
    expect(text).toContain('usage.imageOutputTokenPrice')
    expect(text).toContain('$30.0000 / 1M tokens')
  })

  it('exports all 2500 rows across 3 pages of 1000 with 2s Retry-After backoff on page 2 and UTF-8 BOM (AC77)', async () => {
    vi.useFakeTimers()
    const makeRow = (index: number) => ({
      request_id: `req-${index}`,
      actual_cost: 0.00000123,
      total_cost: 0.00000234,
      rate_multiplier: 1,
      service_tier: null,
      input_cost: 0.000001,
      output_cost: 0.000001,
      cache_creation_cost: 0,
      cache_read_cost: 0,
      input_tokens: 10,
      output_tokens: 5,
      cache_creation_tokens: 0,
      cache_read_tokens: 0,
      cache_creation_5m_tokens: 0,
      cache_creation_1h_tokens: 0,
      image_count: 0,
      image_size: null,
      first_token_ms: 10,
      duration_ms: 100,
      created_at: '2026-03-08T00:00:00Z',
      model: `m-${index}`,
      reasoning_effort: null,
      requested_reasoning_effort: null,
      api_key: { name: 'k' },
    })

    const page1 = Array.from({ length: 1000 }, (_, i) => makeRow(i + 1))
    const page2 = Array.from({ length: 1000 }, (_, i) => makeRow(i + 1001))
    const page3 = Array.from({ length: 500 }, (_, i) => makeRow(i + 2001))

    query
      .mockResolvedValueOnce({ items: page1.slice(0, 1), total: 2500, pages: 125 })
      .mockResolvedValueOnce({ items: page1, total: 2500, pages: 3 })
      .mockRejectedValueOnce({ status: 429, retry_after_seconds: 2, message: 'Too many requests' })
      .mockResolvedValueOnce({ items: page2, total: 2500, pages: 3 })
      .mockResolvedValueOnce({ items: page3, total: 2500, pages: 3 })

    getStatsByDateRange.mockResolvedValue({
      total_requests: 2500,
      total_tokens: 37500,
      total_cost: 1,
      total_actual_cost: 0.5,
      average_duration_ms: 100,
    })
    list.mockResolvedValue({ items: [] })

    let exportedBlob: Blob | null = null
    const originalCreateObjectURL = window.URL.createObjectURL
    const originalRevokeObjectURL = window.URL.revokeObjectURL
    window.URL.createObjectURL = vi.fn((blob: Blob | MediaSource) => {
      exportedBlob = blob as Blob
      return 'blob:usage-export-2500'
    }) as typeof window.URL.createObjectURL
    window.URL.revokeObjectURL = vi.fn(() => {}) as typeof window.URL.revokeObjectURL
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

    try {
      const wrapper = mount(UsageView, {
        global: {
          stubs: {
            AppLayout: AppLayoutStub,
            TablePageLayout: TablePageLayoutStub,
            Pagination: true,
            EmptyState: true,
            Select: true,
            DateRangePicker: true,
            DataTable: DataTableStub,
            Icon: true,
            Teleport: true,
          },
        },
      })
      await flushPromises()

      const setupState = (wrapper.vm as any).$?.setupState
      const exportPromise = setupState.exportToCSV()
      await flushPromises()

      // Page 2 returned 429 with Retry-After: 2 -> must not call retry before 2s
      expect(query).toHaveBeenCalledTimes(3)
      await vi.advanceTimersByTimeAsync(1999)
      expect(query).toHaveBeenCalledTimes(3)
      await vi.advanceTimersByTimeAsync(1)
      await exportPromise
      vi.useRealTimers()

      expect(query).toHaveBeenCalledTimes(5)
      const exportCalls = query.mock.calls.slice(1).map((c) => c[0])
      expect(exportCalls.map((c) => [c.page, c.page_size])).toEqual([
        [1, 1000],
        [2, 1000],
        [2, 1000],
        [3, 1000],
      ])

      const rawCsv = await new Promise<ArrayBuffer>((resolve, reject) => {
        const reader = new FileReader()
        reader.onload = () => resolve(reader.result as ArrayBuffer)
        reader.onerror = () => reject(reader.error)
        reader.readAsArrayBuffer(exportedBlob as Blob)
      })
      const bytes = new Uint8Array(rawCsv)
      expect(Array.from(bytes.slice(0, 3))).toEqual([0xef, 0xbb, 0xbf])
      const lines = new TextDecoder('utf-8', { ignoreBOM: true }).decode(bytes).trim().split('\n')
      // 1 header + 2500 data rows
      expect(lines).toHaveLength(2501)
      expect(lines[1]).toContain(',m-1,')
      expect(lines[2500]).toContain(',m-2500,')
      expect(showSuccess).toHaveBeenCalled()
    } finally {
      window.URL.createObjectURL = originalCreateObjectURL
      window.URL.revokeObjectURL = originalRevokeObjectURL
      clickSpy.mockRestore()
      vi.useRealTimers()
    }
  })
})

describe('user UsageView V10 tabs (error requests fail-closed, snapshot-v2 stats, 0 multiplier)', () => {
  beforeEach(() => {
    publicSettingsState.value = null
    query.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    getStatsByDateRange.mockReset().mockResolvedValue({
      total_requests: 0,
      total_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    list.mockReset().mockResolvedValue({ items: [], pages: 1 })
    listErrors.mockReset().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20 })
    getErrorDetail.mockReset()
    getDashboardSnapshotV2.mockReset().mockResolvedValue({
      generated_at: '2026-12-26T00:00:00Z',
      start_date: '2026-12-20',
      end_date: '2026-12-26',
      granularity: 'day',
      trend: [],
      models: [{ model: 'gpt-5', requests: 2, input_tokens: 10, output_tokens: 5, cache_creation_tokens: 0, cache_read_tokens: 0, total_tokens: 15, actual_cost: 0.12345678 }],
      groups: [{ group_id: 1, group_name: 'Default', requests: 2, total_tokens: 15, actual_cost: 0.12345678 }],
      endpoints: [{ endpoint: '/v1/responses', requests: 2, total_tokens: 15, actual_cost: 0.12345678 }],
    })
  })

  it('hides error requests tab when allow_user_view_error_requests is absent or false', async () => {
    publicSettingsState.value = null
    const wrapperAbsent = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
          TokenUsageTrend: true,
        },
      },
    })
    await flushPromises()
    expect(wrapperAbsent.find('[data-testid="user-usage-tab-details"]').exists()).toBe(true)
    expect(wrapperAbsent.find('[data-testid="user-usage-tab-stats"]').exists()).toBe(true)
    expect(wrapperAbsent.find('[data-testid="user-usage-tab-errors"]').exists()).toBe(false)
    expect(listErrors).not.toHaveBeenCalled()
    expect(getDashboardSnapshotV2).not.toHaveBeenCalled()
    wrapperAbsent.unmount()

    publicSettingsState.value = { allow_user_view_error_requests: false }
    const wrapperFalse = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
          TokenUsageTrend: true,
        },
      },
    })
    await flushPromises()
    expect(wrapperFalse.find('[data-testid="user-usage-tab-errors"]').exists()).toBe(false)
    wrapperFalse.unmount()
  })

  it('shows error tab when enabled, loads snapshot-v2 lazily on stats tab, and preserves 0 multiplier', async () => {
    publicSettingsState.value = { allow_user_view_error_requests: true }
    listErrors.mockResolvedValueOnce({
      items: [
        {
          id: 42,
          created_at: '2026-12-26T00:00:00Z',
          model: 'claude-sonnet-4',
          api_key_name: 'my-key',
          group_name: 'Pro',
          status_code: 429,
          error_category: 'rate_limit',
          duration_ms: 120,
          message: 'Rate limit reached',
          // Ensure extra admin fields if returned are never rendered
          account_id: 999,
          upstream_endpoint: 'https://secret.upstream',
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          Pagination: true,
          EmptyState: true,
          Select: true,
          DateRangePicker: true,
          DataTable: DataTableStub,
          Icon: true,
          Teleport: true,
          TokenUsageTrend: true,
          BaseDialog: true,
        },
      },
    })
    await flushPromises()

    expect(wrapper.find('[data-testid="user-usage-tab-errors"]').exists()).toBe(true)

    // Switch to stats tab -> triggers snapshot-v2
    await wrapper.get('[data-testid="user-usage-tab-stats"]').trigger('click')
    await flushPromises()
    expect(getDashboardSnapshotV2).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('gpt-5')
    expect(wrapper.text()).toContain('Default')
    expect(wrapper.text()).toContain('/v1/responses')

    // Switch to errors tab -> triggers listErrors
    await wrapper.get('[data-testid="user-usage-tab-errors"]').trigger('click')
    await flushPromises()
    expect(listErrors).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).not.toContain('secret.upstream')

    // Verify 0 multiplier preserved in tooltip
    const setupState = (wrapper.vm as any).$?.setupState
    setupState.tooltipData = {
      request_id: 'zero-mult',
      actual_cost: 0,
      total_cost: 0.1,
      rate_multiplier: 0,
      input_cost: 0,
      output_cost: 0,
      cache_creation_cost: 0,
      cache_read_cost: 0,
      input_tokens: 1,
      output_tokens: 1,
    }
    setupState.tooltipVisible = true
    await nextTick()
    expect(wrapper.text()).toContain('0.0x')
    expect(wrapper.text()).not.toContain('Rate1.00x')
    wrapper.unmount()
  })

  it('passes request_type=live (without stream) to detail queries and CSV export, and clears on reset', async () => {
    query.mockResolvedValue({
      items: [{ id: 1, request_id: 'live-1', model: 'gpt-5', request_type: 'live', stream: false, actual_cost: 0, total_cost: 0, input_tokens: 0, output_tokens: 0, cache_read_tokens: 0, cache_creation_tokens: 0, rate_multiplier: 1, created_at: '2026-03-01T00:00:00Z' }],
      total: 1,
      pages: 1,
    })
    getStatsByDateRange.mockResolvedValue({
      total_requests: 1,
      total_tokens: 0,
      total_input_tokens: 0,
      total_output_tokens: 0,
      total_cache_read_tokens: 0,
      total_cache_creation_tokens: 0,
      total_cost: 0,
      total_actual_cost: 0,
      average_duration_ms: 0,
    })
    list.mockResolvedValue({ items: [] })

    const wrapper = mount(UsageView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          TablePageLayout: TablePageLayoutStub,
          DataTable: DataTableStub,
          Pagination: true,
          Select: {
            props: ['modelValue', 'options'],
            emits: ['update:modelValue', 'change'],
            template: `<select :value="modelValue ?? ''" @change="$emit('update:modelValue', $event.target.value || null); $emit('change')"><option v-for="o in options" :key="String(o.value)" :value="o.value ?? ''">{{ o.label }}</option></select>`,
          },
          DateRangePicker: true,
          Icon: true,
          EmptyState: true,
          UserUsageStatsPanel: true,
          UserUsageErrorsPanel: true,
          Teleport: true,
        },
      },
    })
    await flushPromises()

    query.mockClear()
    const select = wrapper.get('[data-testid="user-usage-request-type-select"]')
    await select.setValue('live')
    await flushPromises()

    expect(query).toHaveBeenCalledTimes(1)
    const queryParams = query.mock.calls[0][0]
    expect(queryParams.request_type).toBe('live')
    expect(queryParams).not.toHaveProperty('stream')

    // Export reuses buildUsageQueryParams() with request_type=live.
    const setupState = (wrapper.vm as any).$?.setupState
    expect(setupState.buildUsageQueryParams(1, 500)).toMatchObject({ request_type: 'live' })
    expect(setupState.buildUsageQueryParams(1, 500)).not.toHaveProperty('stream')

    // Reset clears request_type.
    query.mockClear()
    setupState.resetFilters()
    await flushPromises()
    expect(query).toHaveBeenCalledTimes(1)
    expect(query.mock.calls[0][0].request_type).toBeUndefined()
    wrapper.unmount()
  })
})
