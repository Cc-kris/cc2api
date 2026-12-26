import { beforeEach, describe, expect, it, vi } from 'vitest'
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
  showWarning,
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
  showWarning: vi.fn(),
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
  useAppStore: () => ({ showError, showSuccess, showWarning, showInfo })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'test-token' })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) =>
        key === 'admin.accounts.bulkActions.refreshWarnings.missing_project_id_temporary'
          ? 'missing_project_id_temporary (will retry automatically)'
          : key
    })
  }
})

const DataTableStub = {
  props: ['columns', 'data'],
  template: `
    <div>
      <div v-for="row in data" :key="row.id" :data-test="'row-' + row.id">{{ row.name }}</div>
    </div>
  `
}

const AccountBulkActionsBarStub = {
  props: ['selectedIds'],
  emits: ['select-page', 'refresh-token'],
  template: `
    <div>
      <button data-test="select-two" @click="$emit('select-page')">select</button>
      <button data-test="bulk-refresh" @click="$emit('refresh-token')">refresh</button>
    </div>
  `
}

function mountView() {
  return mount(AccountsView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: DataTableStub,
        Pagination: true,
        ConfirmDialog: true,
        AccountTableActions: true,
        AccountTableFilters: true,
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
        TotpStepUpDialog: true,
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
}

describe('AccountsView batch refresh per-item feedback (V09-AC131)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    vi.stubGlobal('confirm', vi.fn(() => true))

    listAccounts.mockResolvedValue({
      items: [
        { id: 1, name: 'AG-One', platform: 'antigravity', type: 'oauth', status: 'active', schedulable: true },
        { id: 2, name: 'AG-Two', platform: 'antigravity', type: 'oauth', status: 'active', schedulable: true }
      ],
      total: 2,
      page: 1,
      page_size: 20,
      pages: 1
    })
    listWithEtag.mockResolvedValue({ notModified: true, etag: null, data: null })
    getBatchTodayStats.mockResolvedValue({ stats: {} })
    getAllProxies.mockResolvedValue([])
    getAllGroups.mockResolvedValue([])
  })

  it('shows per-item error and warning feedback on partial failure and keeps the view reloaded', async () => {
    batchRefresh.mockResolvedValueOnce({
      total: 3,
      success: 2,
      failed: 1,
      errors: [{ account_id: 2, error: 'OAuth authorization rejected: invalid_grant' }],
      warnings: [{ account_id: 1, warning: 'missing_project_id_temporary' }]
    })

    const wrapper = mountView()
    try {
      await flushPromises()
      await wrapper.get('[data-test="select-two"]').trigger('click')
      await wrapper.get('[data-test="bulk-refresh"]').trigger('click')
      await flushPromises()

      expect(batchRefresh).toHaveBeenCalledWith([1, 2], { idempotencyKey: expect.any(String) })
      expect(showSuccess).not.toHaveBeenCalled()
      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkActions.refreshTokenPartialWithWarnings')

      const feedback = wrapper.get('[data-testid="batch-refresh-feedback"]')
      expect(feedback.text()).toContain('AG-Two (#2)')
      expect(feedback.text()).toContain('OAuth authorization rejected: invalid_grant')
      expect(feedback.text()).toContain('AG-One (#1)')
      expect(feedback.text()).toContain('missing_project_id_temporary (will retry automatically)')
      expect(listAccounts).toHaveBeenCalledTimes(2)

      await wrapper.get('[data-testid="dismiss-batch-refresh-feedback"]').trigger('click')
      expect(wrapper.find('[data-testid="batch-refresh-feedback"]').exists()).toBe(false)
    } finally {
      wrapper.unmount()
    }
  })

  it('surfaces Antigravity warnings with showWarning instead of claiming plain success', async () => {
    batchRefresh.mockResolvedValueOnce({
      total: 2,
      success: 2,
      failed: 0,
      errors: [],
      warnings: [{ account_id: 1, warning: 'missing_project_id_temporary' }]
    })

    const wrapper = mountView()
    try {
      await flushPromises()
      await wrapper.get('[data-test="select-two"]').trigger('click')
      await wrapper.get('[data-test="bulk-refresh"]').trigger('click')
      await flushPromises()

      expect(showSuccess).not.toHaveBeenCalled()
      expect(showError).not.toHaveBeenCalled()
      expect(showWarning).toHaveBeenCalledWith('admin.accounts.bulkActions.refreshTokenWarningsOnly')
      expect(wrapper.get('[data-testid="batch-refresh-warnings"]').text()).toContain('AG-One (#1)')
      expect(wrapper.get('[data-testid="batch-refresh-warnings"]').text()).toContain(
        'missing_project_id_temporary (will retry automatically)'
      )
    } finally {
      wrapper.unmount()
    }
  })

  it('shows success toast and clears inline feedback when all refreshes succeed cleanly', async () => {
    batchRefresh.mockResolvedValueOnce({
      total: 2,
      success: 2,
      failed: 0,
      errors: [],
      warnings: []
    })

    const wrapper = mountView()
    try {
      await flushPromises()
      await wrapper.get('[data-test="select-two"]').trigger('click')
      await wrapper.get('[data-test="bulk-refresh"]').trigger('click')
      await flushPromises()

      expect(showSuccess).toHaveBeenCalledWith('admin.accounts.bulkActions.refreshTokenSuccess')
      expect(showWarning).not.toHaveBeenCalled()
      expect(showError).not.toHaveBeenCalled()
      expect(wrapper.find('[data-testid="batch-refresh-feedback"]').exists()).toBe(false)
    } finally {
      wrapper.unmount()
    }
  })
})
