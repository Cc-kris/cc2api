import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import AccountsView from '../AccountsView.vue'

const {
  listAccounts,
  listWithEtag,
  getBatchTodayStats,
  getAllProxies,
  getAllGroups,
  batchRefresh,
  showError,
  showSuccess,
  showInfo
} = vi.hoisted(() => ({
  listAccounts: vi.fn(),
  listWithEtag: vi.fn(),
  getBatchTodayStats: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn(),
  batchRefresh: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
  showInfo: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list: listAccounts,
      listWithEtag,
      getBatchTodayStats,
      delete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh,
      toggleSchedulable: vi.fn(),
      batchTestActive: vi.fn()
    },
    proxies: { getAll: getAllProxies },
    groups: { getAll: getAllGroups }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess, showInfo })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'test-token' })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key
    })
  }
})

const DataTableStub = {
  props: ['columns', 'data'],
  template: '<div data-test="data-table"></div>'
}

const AccountBulkActionsBarStub = {
  props: ['selectedIds'],
  emits: ['refresh-token', 'select-visible', 'clear'],
  template: `
    <div>
      <span data-test="selected-ids">{{ JSON.stringify(selectedIds) }}</span>
      <button type="button" data-test="refresh-token" @click="$emit('refresh-token')">refresh</button>
    </div>
  `
}

describe('AccountsView batch refresh selection retention and idempotency (AC135)', () => {
  const originalConfirm = globalThis.confirm

  beforeEach(() => {
    localStorage.clear()
    globalThis.confirm = vi.fn(() => true)
    listAccounts.mockReset().mockResolvedValue({
      items: [
        { id: 1, name: 'acc-1', platform: 'openai', type: 'oauth', status: 'active', schedulable: true },
        { id: 2, name: 'acc-2', platform: 'openai', type: 'oauth', status: 'active', schedulable: true },
        { id: 3, name: 'acc-3', platform: 'openai', type: 'oauth', status: 'active', schedulable: true }
      ],
      total: 3,
      page: 1,
      page_size: 20,
      pages: 1
    })
    listWithEtag.mockReset().mockResolvedValue({ notModified: true, etag: null, data: null })
    getBatchTodayStats.mockReset().mockResolvedValue({ stats: {} })
    getAllProxies.mockReset().mockResolvedValue([])
    getAllGroups.mockReset().mockResolvedValue([])
    batchRefresh.mockReset()
    showError.mockReset()
    showSuccess.mockReset()
    showInfo.mockReset()
  })

  afterEach(() => {
    globalThis.confirm = originalConfirm
  })

  const mountView = () =>
    mount(AccountsView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: {
            template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
          },
          DataTable: DataTableStub,
          Pagination: true,
          ConfirmDialog: true,
          AccountTableActions: { template: '<div><slot name="beforeCreate" /><slot name="after" /></div>' },
          AccountTableFilters: { template: '<div></div>' },
          AccountBulkActionsBar: AccountBulkActionsBarStub,
          AccountActionMenu: true,
          ImportDataModal: true,
          ReAuthAccountModal: true,
          AccountTestModal: true,
          AccountStatsModal: true,
          ScheduledTestsPanel: true,
          SyncFromCrsModal: true,
          TempUnschedStatusModal: true,
          ErrorPassthroughRulesModal: true,
          TLSFingerprintProfilesModal: true,
          CreateAccountModal: true,
          EditAccountModal: true,
          BulkEditAccountModal: true,
          PlatformTypeBadge: true,
          AccountCapacityCell: true,
          AccountStatusIndicator: true,
          AccountTodayStatsCell: true,
          AccountGroupsCell: true,
          AccountUsageCell: true,
          Icon: true
        }
      }
    })

  it('retains only failed_ids on partial failure, sends Idempotency-Key, and clears on retry success', async () => {
    batchRefresh
      .mockResolvedValueOnce({
        total: 3,
        success: 2,
        failed: 1,
        success_ids: [1, 3],
        failed_ids: [2],
        errors: [{ account_id: 2, error: 'token revoked' }]
      })
      .mockResolvedValueOnce({
        total: 1,
        success: 1,
        failed: 0,
        success_ids: [2],
        failed_ids: [],
        errors: []
      })

    const wrapper = mountView()
    await flushPromises()

    ;(wrapper.vm as any).setSelectedIds([1, 2, 3])
    await flushPromises()
    expect(wrapper.get('[data-test="selected-ids"]').text()).toBe('[1,2,3]')

    await wrapper.get('[data-test="refresh-token"]').trigger('click')
    await flushPromises()

    expect(batchRefresh).toHaveBeenCalledTimes(1)
    const [firstIds, firstOpts] = batchRefresh.mock.calls[0]
    expect(firstIds).toEqual([1, 2, 3])
    expect(typeof firstOpts?.idempotencyKey).toBe('string')
    expect(firstOpts.idempotencyKey.length).toBeGreaterThan(0)
    expect(wrapper.get('[data-test="selected-ids"]').text()).toBe('[2]')
    expect(showError).toHaveBeenCalledWith(
      'admin.accounts.bulkActions.partialSuccess:{"success":2,"failed":1}'
    )

    // Retry directly with the retained failed ID; must send a fresh Idempotency-Key.
    await wrapper.get('[data-test="refresh-token"]').trigger('click')
    await flushPromises()

    expect(batchRefresh).toHaveBeenCalledTimes(2)
    const [secondIds, secondOpts] = batchRefresh.mock.calls[1]
    expect(secondIds).toEqual([2])
    expect(secondOpts.idempotencyKey).not.toBe(firstOpts.idempotencyKey)
    expect(wrapper.get('[data-test="selected-ids"]').text()).toBe('[]')
    expect(showSuccess).toHaveBeenCalledWith(
      'admin.accounts.bulkActions.refreshTokenSuccess:{"count":1}'
    )
    wrapper.unmount()
  })
})
