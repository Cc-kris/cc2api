import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import AccountsView from '../AccountsView.vue'
import type { StepUpController } from '@/composables/useStepUp'

const {
  list,
  listWithEtag,
  exportData,
  showSuccess,
  showError,
} = vi.hoisted(() => ({
  list: vi.fn(),
  listWithEtag: vi.fn(),
  exportData: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list,
      listWithEtag,
      exportData,
      getBatchUsage: async () => ({}),
      getBatchTodayStats: async () => ({ stats: {} }),
    },
    proxies: { getAll: async () => [] },
    groups: { getAll: async () => [] },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError, showWarning: vi.fn(), showInfo: vi.fn() }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'fixture' }),
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key }),
}))

enableAutoUnmount(afterEach)

let capturedController: StepUpController | null = null

function mountAccountsView() {
  capturedController = null
  return mount(AccountsView, {
    global: {
      stubs: {
        AppLayout: { template: '<main><slot /></main>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
        DataTable: { template: '<div />' },
        Pagination: { template: '<div />' },
        ConfirmDialog: {
          props: ['show', 'title'],
          emits: ['confirm', 'cancel'],
          template: '<div v-if="show" data-test="confirm-dialog"><button data-test="confirm-btn" @click="$emit(\'confirm\')">confirm</button><slot /></div>',
        },
        AccountTableActions: {
          template: '<div><slot name="after" /></div>',
        },
        AccountTableFilters: { template: '<div />' },
        AccountBulkActionsBar: { template: '<div />' },
        AccountActionMenu: { template: '<div />' },
        CreateAccountModal: { template: '<div />' },
        EditAccountModal: { template: '<div />' },
        BulkEditAccountModal: { template: '<div />' },
        SyncFromCrsModal: { template: '<div />' },
        TempUnschedStatusModal: { template: '<div />' },
        ImportDataModal: { template: '<div />' },
        ReAuthAccountModal: { template: '<div />' },
        AccountTestModal: { template: '<div />' },
        AccountStatsModal: { template: '<div />' },
        ScheduledTestsPanel: { template: '<div />' },
        ErrorPassthroughRulesModal: { template: '<div />' },
        TLSFingerprintProfilesModal: { template: '<div />' },
        TotpStepUpDialog: {
          props: ['controller'],
          setup(props: { controller: StepUpController }) {
            capturedController = props.controller
            return {}
          },
          template: '<div data-test="step-up-dialog" />',
        },
      },
    },
  })
}

describe('AccountsView export step-up cancellation & retry (V08-AC104)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    list.mockResolvedValue({ items: [], total: 0, pages: 0 })
    listWithEtag.mockResolvedValue({ items: [], total: 0, pages: 0, notModified: false })
  })

  it('silently exits without error toast when user cancels export step-up', async () => {
    const wrapper = mountAccountsView()
    await flushPromises()
    expect(capturedController).not.toBeNull()

    exportData.mockRejectedValueOnce({ status: 403, code: 'STEP_UP_REQUIRED' })

    await wrapper.findAll('button').find(b => b.text().includes('admin.accounts.moreActions'))!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find(b => b.text().includes('admin.accounts.dataExport'))!.trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="confirm-btn"]').trigger('click')
    await flushPromises()

    expect(capturedController!.visible.value).toBe(true)
    capturedController!.onCancel()
    await flushPromises()

    expect(exportData).toHaveBeenCalledTimes(1)
    expect(showError).not.toHaveBeenCalled()
    expect(showSuccess).not.toHaveBeenCalled()
  })

  it('retries export and shows success after TOTP verification', async () => {
    const wrapper = mountAccountsView()
    await flushPromises()

    const createObjectURL = vi.fn(() => 'blob:accounts')
    const revokeObjectURL = vi.fn()
    const origCreateObjectURL = URL.createObjectURL
    const origRevokeObjectURL = URL.revokeObjectURL
    URL.createObjectURL = createObjectURL
    URL.revokeObjectURL = revokeObjectURL

    exportData
      .mockRejectedValueOnce({ status: 403, code: 'STEP_UP_REQUIRED' })
      .mockResolvedValueOnce({ accounts: [] })

    await wrapper.findAll('button').find(b => b.text().includes('admin.accounts.moreActions'))!.trigger('click')
    await flushPromises()
    await wrapper.findAll('button').find(b => b.text().includes('admin.accounts.dataExport'))!.trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="confirm-btn"]').trigger('click')
    await flushPromises()

    expect(capturedController!.visible.value).toBe(true)
    capturedController!.onVerified()
    await flushPromises()

    expect(exportData).toHaveBeenCalledTimes(2)
    expect(showSuccess).toHaveBeenCalledWith('admin.accounts.dataExported')
    expect(showError).not.toHaveBeenCalled()

    URL.createObjectURL = origCreateObjectURL
    URL.revokeObjectURL = origRevokeObjectURL
  })
})
