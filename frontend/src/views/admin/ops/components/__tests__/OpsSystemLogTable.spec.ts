import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import OpsSystemLogTable from '../OpsSystemLogTable.vue'
import LogRetentionSelect from '../LogRetentionSelect.vue'
import enLocale from '@/i18n/locales/en'
import zhLocale from '@/i18n/locales/zh'

const viewport = vi.hoisted(() => ({ desktop: true }))
vi.mock('@vueuse/core', () => ({ useMediaQuery: () => ref(viewport.desktop) }))

const mockListSystemLogs = vi.fn()
const mockCleanupSystemLogs = vi.fn()
const mockGetSystemLogSinkHealth = vi.fn()
const mockGetAuthCacheInvalidationHealth = vi.fn()
const mockGetRuntimeLogConfig = vi.fn()
const mockUpdateRuntimeLogConfig = vi.fn()
const mockShowError = vi.fn()

vi.mock('@/api/admin/ops', () => ({
  opsAPI: {
    listSystemLogs: (...args: any[]) => mockListSystemLogs(...args),
    cleanupSystemLogs: (...args: any[]) => mockCleanupSystemLogs(...args),
    getSystemLogSinkHealth: (...args: any[]) => mockGetSystemLogSinkHealth(...args),
    getAuthCacheInvalidationHealth: (...args: any[]) => mockGetAuthCacheInvalidationHealth(...args),
    getRuntimeLogConfig: (...args: any[]) => mockGetRuntimeLogConfig(...args),
    updateRuntimeLogConfig: (...args: any[]) => mockUpdateRuntimeLogConfig(...args),
  },
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({
    showError: (...args: any[]) => mockShowError(...args),
    showSuccess: vi.fn(),
  }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

const SelectStub = defineComponent({
  name: 'SelectControlStub',
  props: {
    modelValue: {
      type: [String, Number],
      default: '',
    },
  },
  emits: ['update:modelValue'],
  template: '<div class="select-stub" />',
})

const PaginationStub = defineComponent({
  name: 'PaginationStub',
  template: '<div class="pagination-stub" />',
})

const runtimeConfig = {
  level: 'info',
  enable_sampling: false,
  sampling_initial: 100,
  sampling_thereafter: 100,
  caller: true,
  stacktrace_level: 'error',
  retention_days: 30,
  request_retention_days: 90,
}

const sinkHealth = {
  queue_depth: 0,
  queue_capacity: 5000,
  dropped_count: 0,
  write_failed_count: 0,
  written_count: 1,
  avg_write_delay_ms: 0,
}

describe('OpsSystemLogTable host & api_key_id filters', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    mockListSystemLogs.mockResolvedValue({
      items: [
        {
          id: 1,
          created_at: '2026-07-14T00:10:01Z',
          host: 'api-node-1',
          level: 'warn',
          component: 'app',
          message: 'request failed',
          api_key_id: 56,
        },
      ],
      total: 1,
      page: 1,
      page_size: 20,
    })
    mockCleanupSystemLogs.mockResolvedValue({ deleted: 1 })
    mockGetSystemLogSinkHealth.mockResolvedValue(sinkHealth)
    mockGetRuntimeLogConfig.mockResolvedValue(runtimeConfig)
    mockUpdateRuntimeLogConfig.mockImplementation(async (cfg: any) => cfg)
    viewport.desktop = true
  })

  it('renders host and api_key_id and sends them in list and cleanup requests', async () => {
    const wrapper = mount(OpsSystemLogTable, {
      global: {
        stubs: {
          Select: SelectStub,
          Pagination: PaginationStub,
        },
      },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('api-node-1')
    expect(wrapper.text()).toContain('key=56')

    const hostLabel = wrapper.findAll('label').find((label) => label.text().includes('admin.ops.systemLogs.host'))
    expect(hostLabel).toBeDefined()
    await hostLabel!.find('input').setValue(' api-node-2 ')

    const keyIdLabel = wrapper.findAll('label').find((label) => label.text().includes('admin.ops.systemLogs.keyId'))
    expect(keyIdLabel).toBeDefined()
    await keyIdLabel!.find('input').setValue(' 77 ')

    const searchButton = wrapper.findAll('button').find((button) => button.text() === '查询')
    expect(searchButton).toBeDefined()
    await searchButton!.trigger('click')
    await flushPromises()

    expect(mockListSystemLogs).toHaveBeenLastCalledWith(
      expect.objectContaining({ host: 'api-node-2', api_key_id: 77 })
    )

    const cleanupButton = wrapper.findAll('button').find((button) => button.text() === '按当前筛选清理')
    expect(cleanupButton).toBeDefined()
    await cleanupButton!.trigger('click')
    await flushPromises()

    expect(mockCleanupSystemLogs).toHaveBeenCalledWith(
      expect.objectContaining({ host: 'api-node-2', api_key_id: 77 })
    )
  })

  it.each([
    ['zh', zhLocale],
    ['en', enLocale],
  ])('defines Ops systemLogs and errorDetail.apiKeyPrefix translations for %s', (_name, locale: any) => {
    expect(locale.admin.ops.systemLogs.host).toBe('Host')
    expect(locale.admin.ops.systemLogs.keyId).toBe('KEY ID')
    expect(locale.admin.ops.systemLogs.cleanupFilterRequired).toBeTruthy()
    expect(locale.admin.ops.systemLogs.requestRetentionDays).toBeTruthy()
    expect(locale.admin.ops.errorDetail.apiKeyPrefix).toBeTruthy()
  })

  it('disables saving runtime config when initial load fails and surfaces cleanup filter error', async () => {
    mockGetRuntimeLogConfig.mockRejectedValueOnce(new Error('load failed'))
    mockCleanupSystemLogs.mockRejectedValueOnce({
      response: { data: { code: 'OPS_SYSTEM_LOG_CLEANUP_FILTER_REQUIRED' } },
    })

    const wrapper = mount(OpsSystemLogTable, {
      global: {
        stubs: {
          Select: SelectStub,
          Pagination: PaginationStub,
        },
      },
    })
    await flushPromises()

    expect(wrapper.findAllComponents(LogRetentionSelect)).toHaveLength(2)
    const saveButton = wrapper.findAll('button').find((button) => button.text() === '保存并生效')
    expect(saveButton?.attributes('disabled')).toBeDefined()

    const cleanupButton = wrapper.findAll('button').find((button) => button.text() === '按当前筛选清理')
    await cleanupButton!.trigger('click')
    await flushPromises()

    expect(mockShowError).toHaveBeenCalledWith('admin.ops.systemLogs.cleanupFilterRequired')
  })

  it('loads and displays auth cache invalidation health summary and locale keys', async () => {
    mockGetAuthCacheInvalidationHealth.mockResolvedValue({
      outbox: {
        running: true,
        processed: 42,
        failures: 1,
        pending: 3,
        oldest_lag: 5000000000,
        last_error: 'redis timeout',
        healthy_sla: 35000000000,
        recovery_sla: 360000000000,
        max_attempts: 2,
      },
      subscriber: {
        connected: true,
        failures: 0,
      },
      lookup: {
        total: 100,
        rejected: 4,
        in_flight: 2,
        capacity: 64,
      },
      invalid_abuse: {
        enabled: true,
        tracked: 12,
        capacity: 16384,
        recorded: 55,
        blocks: 2,
        rejected: 9,
        expired: 3,
        overflowed: 0,
        global_blocked: 0,
      },
    })

    const wrapper = mount(OpsSystemLogTable, {
      global: {
        stubs: {
          Select: SelectStub,
          Pagination: PaginationStub,
        },
      },
    })
    await flushPromises()

    expect(mockGetAuthCacheInvalidationHealth).toHaveBeenCalledTimes(1)
    const strip = wrapper.find('[data-testid="auth-cache-invalidation-health"]')
    expect(strip.exists()).toBe(true)
    expect(strip.text()).toContain('admin.ops.systemLogs.authCacheSubscriberConnected')
    expect(strip.text()).toContain('3')
    expect(strip.text()).toContain('2/64')
    expect(strip.text()).toContain('12/16384')
    expect(strip.text()).toContain('9')

    expect(zhLocale.admin.ops.systemLogs.authCacheHealthTitle).toBeTruthy()
    expect(enLocale.admin.ops.systemLogs.authCacheHealthTitle).toBeTruthy()
  })
})
