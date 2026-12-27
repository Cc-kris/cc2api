import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import UsageCleanupDialog from '../UsageCleanupDialog.vue'

const { listCleanupTasks, createCleanupTask, cancelCleanupTask, showError, showSuccess } = vi.hoisted(() => ({
  listCleanupTasks: vi.fn(),
  createCleanupTask: vi.fn(),
  cancelCleanupTask: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('@/api/admin/usage', () => {
  const api = {
    listCleanupTasks,
    createCleanupTask,
    cancelCleanupTask,
  }
  return {
    adminUsageAPI: api,
    default: api,
  }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
    showWarning: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

describe('UsageCleanupDialog request-seq guard', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.clearAllMocks()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('discards stale listCleanupTasks response when a newer request has already resolved', async () => {
    let resolveFirst: (v: unknown) => void = () => {}
    let resolveSecond: (v: unknown) => void = () => {}

    listCleanupTasks
      .mockReturnValueOnce(new Promise((r) => { resolveFirst = r }))
      .mockReturnValueOnce(new Promise((r) => { resolveSecond = r }))

    const wrapper = mount(UsageCleanupDialog, {
      props: {
        show: false,
        filters: {},
        startDate: '2026-12-01',
        endDate: '2026-12-02',
      },
      global: {
        stubs: {
          BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
          ConfirmDialog: true,
          Pagination: true,
          UsageFilters: true,
        },
      },
    })

    await wrapper.setProps({ show: true })
    expect(listCleanupTasks).toHaveBeenCalledTimes(1)

    // Trigger second (newer) refresh request before first resolves
    const refreshBtn = wrapper.findAll('button').find((b) => b.text() === 'common.refresh')!
    await refreshBtn.trigger('click')
    expect(listCleanupTasks).toHaveBeenCalledTimes(2)

    resolveSecond({
      items: [{ id: 202, status: 'succeeded', deleted_rows: 50, created_at: '2026-12-02T00:00:00Z', filters: { start_time: '2026-12-01T00:00:00Z', end_time: '2026-12-02T00:00:00Z' } }],
      total: 1,
      page: 1,
      page_size: 5,
    })
    await flushPromises()
    expect(wrapper.text()).toContain('#202')

    // Now stale first response resolves — must NOT overwrite #202
    resolveFirst({
      items: [{ id: 101, status: 'pending', deleted_rows: 0, created_at: '2026-12-01T00:00:00Z', filters: { start_time: '2026-12-01T00:00:00Z', end_time: '2026-12-02T00:00:00Z' } }],
      total: 1,
      page: 1,
      page_size: 5,
    })
    await flushPromises()
    expect(wrapper.text()).toContain('#202')
    expect(wrapper.text()).not.toContain('#101')
  })
})
