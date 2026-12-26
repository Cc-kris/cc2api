import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import AccountsView from '../AccountsView.vue'
import AccountPriorityCell from '@/components/account/AccountPriorityCell.vue'
import AccountUpstreamLink from '@/components/account/AccountUpstreamLink.vue'
import type { Account } from '@/types'
import type { StepUpController } from '@/composables/useStepUp'

const {
  list,
  listWithEtag,
  getById,
  getAvailableModels,
  batchDelete,
  exportData,
  getProxies,
  getGroups,
  showSuccess,
  showError,
} = vi.hoisted(() => ({
  list: vi.fn(),
  listWithEtag: vi.fn(),
  getById: vi.fn(),
  getAvailableModels: vi.fn().mockResolvedValue([]),
  batchDelete: vi.fn(),
  exportData: vi.fn(),
  getProxies: vi.fn().mockResolvedValue([]),
  getGroups: vi.fn().mockResolvedValue([]),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list,
      listWithEtag,
      getById,
      getAvailableModels,
      batchDelete,
      exportData,
      getBatchUsage: async () => ({}),
      getBatchTodayStats: async () => ({ stats: {} }),
    },
    proxies: { getAll: getProxies },
    groups: { getAll: getGroups },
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
beforeEach(() => localStorage.clear())

let capturedController: StepUpController | null = null

function mountAccountsView(renderCells = false) {
  capturedController = null
  return mount(AccountsView, {
    global: {
      stubs: {
        AppLayout: { template: '<main><slot /></main>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
        DataTable: renderCells ? {
          name: 'DataTable',
          props: ['data', 'columns'],
          emits: ['sort'],
          template: '<div><div v-for="row in data" :key="row.id" :data-test="`row-${row.id}`"><slot name="cell-name" :row="row" :value="row.name" /><slot name="cell-priority" :row="row" :value="row.priority" /><slot name="cell-groups" :row="row" /><slot name="cell-actions" :row="row" /></div></div>'
        } : { name: 'DataTable', props: ['data', 'columns'], emits: ['sort'], template: '<div />' },
        Pagination: { name: 'Pagination', emits: ['update:page', 'update:pageSize'], template: '<div />' },
        ConfirmDialog: {
          props: ['show', 'title'],
          emits: ['confirm', 'cancel'],
          template: '<div v-if="show" data-test="confirm-dialog"><button data-test="confirm-btn" @click="$emit(\'confirm\')">confirm</button><slot /></div>',
        },
        AccountTableActions: {
          emits: ['refresh'],
          template: '<div><button data-test="refresh" @click="$emit(\'refresh\')">refresh</button><slot name="after" /></div>',
        },
        AccountTableFilters: {
          name: 'AccountTableFilters',
          emits: ['update:searchQuery'],
          props: ['groups'],
          template: '<div data-test="account-filters">{{ groups.map(group => group.name).join(", ") }}</div>',
        },
        AccountActionMenu: { name: 'AccountActionMenu', emits: ['reauth', 'test', 'stats', 'schedule'], template: '<div />' },
        CreateAccountModal: { template: '<div />' },
        EditAccountModal: { name: 'EditAccountModal', props: ['show', 'account'], emits: ['close'], template: '<div />' },
        BulkEditAccountModal: { template: '<div />' },
        SyncFromCrsModal: { template: '<div />' },
        TempUnschedStatusModal: { template: '<div />' },
        ImportDataModal: { template: '<div />' },
        ReAuthAccountModal: { name: 'ReAuthAccountModal', props: ['show', 'account'], emits: ['close'], template: '<div />' },
        AccountTestModal: { name: 'AccountTestModal', props: ['show', 'account'], emits: ['close'], template: '<div />' },
        AccountStatsModal: { name: 'AccountStatsModal', props: ['show', 'account'], emits: ['close'], template: '<div />' },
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

  it('wires priority updates/errors and upstream links into their account table slots (V09-T21)', async () => {
    const account = {
      id: 21, name: 'Fixture API account', platform: 'openai', type: 'apikey',
      priority: 100, status: 'active', schedulable: true, groups: [],
      credentials: { base_url: 'https://fixture.example.com/v1?key=private' }, extra: {}
    } as unknown as Account
    list.mockResolvedValue({ items: [account], total: 1, pages: 1 })
    const wrapper = mountAccountsView(true)
    await flushPromises()
    expect(wrapper.findComponent(AccountUpstreamLink).exists()).toBe(true)
    expect(wrapper.get('a').attributes('href')).toBe('https://fixture.example.com')
    const cell = wrapper.findComponent(AccountPriorityCell)
    expect(cell.props('account').priority).toBe(100)
    cell.vm.$emit('updated', { ...account, priority: 90 })
    await flushPromises()
    expect(cell.props('account').priority).toBe(90)
    cell.vm.$emit('error', 'Fixture error')
    expect(showError).toHaveBeenCalledWith('Fixture error')
  })
})

describe('AccountsView independent proxy and group loading (V09-AC118)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    list.mockResolvedValue({ items: [], total: 0, pages: 1 })
    listWithEtag.mockResolvedValue({ items: [], total: 0, pages: 1, notModified: false })
  })

  it('loads groups without waiting for a rejected or pending proxies request', async () => {
    let rejectProxies!: (error: Error) => void
    let resolveGroups!: (groups: Array<{ id: number; name: string }>) => void
    getProxies.mockReturnValueOnce(new Promise((_, reject) => { rejectProxies = reject }))
    getGroups.mockReturnValueOnce(new Promise(resolve => { resolveGroups = resolve }))
    const wrapper = mountAccountsView()
    resolveGroups([{ id: 7, name: 'Fixture group' }])
    await flushPromises()
    expect(wrapper.get('[data-test="account-filters"]').text()).toBe('Fixture group')

    const logError = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const proxyError = new Error('fixture proxy failure')
      rejectProxies(proxyError)
      await flushPromises()
      expect(logError).toHaveBeenCalledWith('Failed to load proxies:', proxyError)
      expect(wrapper.get('[data-test="account-filters"]').text()).toBe('Fixture group')
    } finally {
      logError.mockRestore()
    }
  })
})

describe('AccountsView filtered selection and bulk delete (V09-AC37)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    list.mockResolvedValue({ items: [], total: 0, pages: 1 })
    listWithEtag.mockResolvedValue({ items: [], total: 0, pages: 1, notModified: false })
  })

  it('retains only failed IDs after a partial delete', async () => {
    const wrapper = mountAccountsView()
    await flushPromises()
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const action = (key: string) => wrapper.findAll('button').find(button => button.text() === `admin.accounts.bulkActions.${key}`)!
    list.mockResolvedValueOnce({ items: [{ id: 1 }, { id: 2 }, { id: 3 }], total: 3, pages: 1 })
    batchDelete.mockResolvedValueOnce({ succeeded_ids: [1, 3], failed_ids: [2] })
    try {
      await action('selectFiltered').trigger('click')
      await flushPromises()
      await action('delete').trigger('click')
      await flushPromises()
      expect(batchDelete).toHaveBeenLastCalledWith([1, 2, 3])
      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkDeletePartial')

      batchDelete.mockResolvedValueOnce({ succeeded_ids: [2], failed_ids: [] })
      await action('delete').trigger('click')
      await flushPromises()
      expect(batchDelete).toHaveBeenLastCalledWith([2])
      expect(action('delete')).toBeUndefined()
    } finally {
      confirm.mockRestore()
    }
  })

  it('does not let a cleared request change selection or a newer request’s loading state', async () => {
    const wrapper = mountAccountsView()
    await flushPromises()
    const action = (key: string) => wrapper.findAll('button').find(button => button.text() === `admin.accounts.bulkActions.${key}`)!
    const firstPage = { items: Array.from({ length: 100 }, (_, index) => ({ id: index + 1 })), total: 101, pages: 2 }
    const oldLastPage = { items: [{ id: 101 }], total: 101, pages: 2 }
    const newPage = { items: [{ id: 200 }], total: 1, pages: 1 }
    let finishOld!: (page: typeof oldLastPage) => void
    let finishNew!: (page: typeof newPage) => void
    list.mockResolvedValueOnce(newPage)
    await action('selectFiltered').trigger('click')
    await flushPromises()

    list.mockResolvedValueOnce(firstPage).mockImplementationOnce(() => new Promise(resolve => { finishOld = resolve }))
    await action('selectFiltered').trigger('click')
    await flushPromises()
    const oldSignal: AbortSignal = list.mock.lastCall![3].signal
    await action('clear').trigger('click')
    expect(oldSignal.aborted).toBe(true)

    list.mockImplementationOnce(() => new Promise(resolve => { finishNew = resolve }))
    await action('selectFiltered').trigger('click')
    finishOld(oldLastPage)
    await flushPromises()
    expect(action('selectFiltered').attributes('disabled')).toBeDefined()
    expect(action('delete')).toBeUndefined()

    finishNew(newPage)
    await flushPromises()
    expect(action('selectFiltered').attributes('disabled')).toBeUndefined()
    expect(action('delete')).toBeDefined()
    expect(showError).not.toHaveBeenCalled()
  })
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

const liteAccount = (id: number) => ({
  id, name: `Fixture ${id}`, platform: 'openai', type: 'oauth',
  status: 'active', schedulable: true, group_ids: [7, 8], extra: {},
  priority: 100, updated_at: '2026-12-01T00:00:00Z', current_concurrency: 2
}) as Account
const accountPage = (items: Account[]) => ({ items, total: 100, pages: 5 })

// These fixtures contain synthetic metadata only. Every account API is mocked.
describe('AccountsView lite lists and scheduler request identity (V09-T35)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    list.mockReset().mockResolvedValue(accountPage([liteAccount(1)]))
    listWithEtag.mockReset().mockResolvedValue({ notModified: true })
    getById.mockReset()
    getGroups.mockResolvedValue([])
    getProxies.mockResolvedValue([])
  })

  const table = (wrapper: ReturnType<typeof mountAccountsView>) => wrapper.getComponent({ name: 'DataTable' })
  const toggleScore = async (wrapper: ReturnType<typeof mountAccountsView>) => {
    await wrapper.findAll('button').find(button => button.text().includes('admin.accounts.moreActions'))!.trigger('click')
    await wrapper.findAll('button').find(button => button.text() === 'admin.accounts.status.schedulerScore')!.trigger('click')
  }

  it('uses lite rows and current score visibility for initial load, paging, size, sorting, search, refresh and selection', async () => {
    const wrapper = mountAccountsView()
    await flushPromises()
    const columns = table(wrapper).props('columns')
    expect(columns).toEqual(expect.arrayContaining([
      expect.objectContaining({ key: 'id', sortable: true }),
      expect.objectContaining({ key: 'priority', sortable: true })
    ]))
    expect(columns.some((column: { key: string }) => column.key === 'scheduler_score')).toBe(false)
    expect(list.mock.lastCall![2]).toMatchObject({ lite: '1', include_scheduler_score: false })
    await toggleScore(wrapper)
    await flushPromises()
    expect(list.mock.lastCall![2]).toMatchObject({ lite: '1', include_scheduler_score: true })
    expect(table(wrapper).props('columns')).toEqual(expect.arrayContaining([expect.objectContaining({ key: 'scheduler_score' })]))

    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    expect(list.mock.lastCall![0]).toBe(2)
    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:pageSize', 50)
    await flushPromises()
    expect(list.mock.lastCall!.slice(0, 2)).toEqual([1, 50])
    table(wrapper).vm.$emit('sort', 'id', 'desc')
    await flushPromises()
    expect(list.mock.lastCall![2]).toMatchObject({ sort_by: 'id', sort_order: 'desc' })
    wrapper.getComponent({ name: 'AccountTableFilters' }).vm.$emit('update:searchQuery', 'Fixture')
    await vi.waitFor(() => expect(list.mock.lastCall![2].search).toBe('Fixture'))
    await wrapper.get('[data-test="refresh"]').trigger('click')
    await flushPromises()
    expect(list.mock.calls.slice(1).every(call => call[2].lite === '1' && call[2].include_scheduler_score === true)).toBe(true)

    await wrapper.findAll('button').find(button => button.text() === 'admin.accounts.bulkActions.selectFiltered')!.trigger('click')
    await flushPromises()
    expect(list.mock.lastCall![2]).toMatchObject({ lite: '1', include_scheduler_score: false })
    await wrapper.get('[data-testid="bulk-edit-filtered"]').trigger('click')
    await flushPromises()
    expect(list.mock.lastCall![2]).toMatchObject({ lite: '1', include_scheduler_score: false })
  })

  it('migrates old column preferences once and preserves a subsequent explicit score choice', async () => {
    localStorage.setItem('account-hidden-columns', '["notes","usage"]')
    localStorage.setItem('account-hidden-columns-version', '1')
    const wrapper = mountAccountsView()
    await flushPromises()
    expect(list.mock.lastCall![2].include_scheduler_score).toBe(false)
    expect(JSON.parse(localStorage.getItem('account-hidden-columns')!)).toEqual(['notes', 'usage', 'scheduler_score'])
    await toggleScore(wrapper)
    await flushPromises()
    wrapper.unmount()
    mountAccountsView()
    await flushPromises()
    expect(list.mock.lastCall![2].include_scheduler_score).toBe(true)
    expect(JSON.parse(localStorage.getItem('account-hidden-columns')!)).toEqual(['notes', 'usage'])
  })

  it('discards late hidden and visible list responses after hiding and re-enabling scores', async () => {
    const hidden = deferred<ReturnType<typeof accountPage>>()
    const visible = deferred<ReturnType<typeof accountPage>>()
    list.mockReturnValueOnce(hidden.promise).mockReturnValueOnce(visible.promise)
    const wrapper = mountAccountsView()
    const hiddenSignal = list.mock.calls[0][3].signal as AbortSignal
    await toggleScore(wrapper)
    const visibleSignal = list.mock.calls[1][3].signal as AbortSignal
    // The menu stays open after choosing a column.
    await wrapper.findAll('button').find(button => button.text() === 'admin.accounts.status.schedulerScore')!.trigger('click')
    await wrapper.findAll('button').find(button => button.text() === 'admin.accounts.status.schedulerScore')!.trigger('click')
    await flushPromises()
    expect(hiddenSignal.aborted).toBe(true)
    expect(visibleSignal.aborted).toBe(true)
    expect(list.mock.lastCall![2].include_scheduler_score).toBe(true)
    hidden.resolve(accountPage([liteAccount(90)]))
    visible.resolve(accountPage([liteAccount(91)]))
    await flushPromises()
    expect(table(wrapper).props('data').map((row: Account) => row.id)).toEqual([1])
    expect(list.mock.calls[0][2].include_scheduler_score).toBe(false)
  })

  it('rejects a list response during filter debounce before the next request starts', async () => {
    const old = deferred<ReturnType<typeof accountPage>>()
    list.mockReturnValueOnce(old.promise)
    const wrapper = mountAccountsView()
    wrapper.getComponent({ name: 'AccountTableFilters' }).vm.$emit('update:searchQuery', 'new')
    old.resolve(accountPage([liteAccount(90)]))
    await flushPromises()
    expect(table(wrapper).props('data')).toEqual([])
    await vi.waitFor(() => expect(list.mock.lastCall![2].search).toBe('new'))
    await flushPromises()
    expect(table(wrapper).props('data').map((row: Account) => row.id)).toEqual([1])
  })

  it('discards a stale ETag response and sends fresh score parameters without the old ETag', async () => {
    const old = deferred<{ notModified: boolean; etag: string; data: ReturnType<typeof accountPage> }>()
    listWithEtag.mockReturnValueOnce(old.promise)
    const wrapper = mountAccountsView()
    await flushPromises()
    const refresh = (wrapper.vm as any).refreshAccountsIncrementally()
    expect(listWithEtag.mock.lastCall![2]).toMatchObject({ lite: '1', include_scheduler_score: false })
    await toggleScore(wrapper)
    await flushPromises()
    old.resolve({ notModified: false, etag: 'old-hidden', data: accountPage([liteAccount(90)]) })
    await refresh
    expect(table(wrapper).props('data')[0].id).toBe(1)
    await (wrapper.vm as any).refreshAccountsIncrementally()
    expect(listWithEtag.mock.lastCall![2]).toMatchObject({ lite: '1', include_scheduler_score: true })
    expect(listWithEtag.mock.lastCall![3]).toEqual({ etag: null })
  })

  it('renders minimum account group references when the group list has not loaded (AC81)', async () => {
    const group = { id: 8, name: 'Group from account', platform: 'openai' } as const
    list.mockResolvedValueOnce(accountPage([{ ...liteAccount(1), groups: [group] }]))
    const wrapper = mountAccountsView(true)
    await flushPromises()
    const row = wrapper.get('[data-test="row-1"]')
    expect(row.text()).toContain(group.name)
    expect(row.text()).not.toContain('undefinedx')
    expect(getById).not.toHaveBeenCalled()
  })

  it('resolves multiple lite group IDs using the independently loaded group list', async () => {
    getGroups.mockResolvedValueOnce([{ id: 7, name: 'Fixture seven' }, { id: 8, name: 'Fixture eight' }])
    const wrapper = mountAccountsView(true)
    await flushPromises()
    expect(wrapper.get('[data-test="row-1"]').text()).toContain('Fixture seven')
    expect(wrapper.get('[data-test="row-1"]').text()).toContain('Fixture eight')
    expect(getById).not.toHaveBeenCalled()
  })

  it('loads full edit data and keeps credentials, groups and omitted runtime fields through lite refreshes', async () => {
    const row = liteAccount(1)
    const full = { ...row, credentials: { base_url: 'https://fixture.example.test' }, credentials_status: { has_api_key: true }, groups: [{ id: 7, name: 'Fixture seven' }] } as Account
    list.mockResolvedValue(accountPage([row]))
    getById.mockResolvedValueOnce(full)
    const wrapper = mountAccountsView(true)
    await flushPromises()
    await wrapper.get('[data-test="row-1"]').findAll('button').find(button => button.text() === 'common.edit')!.trigger('click')
    await flushPromises()
    const modal = wrapper.getComponent({ name: 'EditAccountModal' })
    expect(getById).toHaveBeenCalledWith(1, expect.any(AbortSignal))
    expect(modal.props('show')).toBe(true)
    expect(modal.props('account').credentials_status).toEqual({ has_api_key: true })
    const { current_concurrency: _counter, ...next } = row
    listWithEtag.mockResolvedValueOnce({ notModified: false, etag: 'fresh', data: accountPage([
      { ...next, priority: 90, quota_daily_used: 0, scheduler_scores: [{ group_id: 7, score: 0 }] } as Account
    ]) })
    await (wrapper.vm as any).refreshAccountsIncrementally()
    await flushPromises()
    expect(table(wrapper).props('data')[0]).toMatchObject({ current_concurrency: 2, priority: 90, quota_daily_used: 0, scheduler_scores: [{ group_id: 7, score: 0 }] })
    expect(modal.props('account')).toMatchObject({ credentials: full.credentials, credentials_status: full.credentials_status, groups: full.groups, current_concurrency: 2, priority: 90 })
  })

  it.each([
    ['reauth', 'ReAuthAccountModal'], ['test', 'AccountTestModal'], ['stats', 'AccountStatsModal']
  ])('loads a full account before opening %s', async (action, modalName) => {
    const row = liteAccount(1)
    const pending = deferred<Account>()
    getById.mockReturnValueOnce(pending.promise)
    const wrapper = mountAccountsView()
    await flushPromises()
    wrapper.getComponent({ name: 'AccountActionMenu' }).vm.$emit(action, row)
    await flushPromises()
    const modal = wrapper.getComponent({ name: modalName })
    expect(modal.props('show')).toBe(false)
    const full = { ...row, credentials: { oauth_type: 'fixture' } }
    pending.resolve(full)
    await flushPromises()
    expect(modal.props('show')).toBe(true)
    expect(modal.props('account')).toEqual(full)
  })

  it('cancels the previous detail lookup and rejects its late response', async () => {
    const old = deferred<Account>()
    const next = deferred<Account>()
    getById.mockReturnValueOnce(old.promise).mockReturnValueOnce(next.promise)
    const wrapper = mountAccountsView()
    await flushPromises()
    const menu = wrapper.getComponent({ name: 'AccountActionMenu' })
    menu.vm.$emit('reauth', liteAccount(1))
    const oldSignal = getById.mock.lastCall![1] as AbortSignal
    menu.vm.$emit('reauth', liteAccount(2))
    expect(oldSignal.aborted).toBe(true)
    next.resolve({ ...liteAccount(2), credentials: {} })
    await flushPromises()
    old.resolve({ ...liteAccount(1), credentials: {} })
    await flushPromises()
    expect(wrapper.getComponent({ name: 'ReAuthAccountModal' }).props('account').id).toBe(2)
    expect(showError).not.toHaveBeenCalled()
  })

  it.each(['close', 'filter', 'page', 'unmount'])('cancels pending detail data on %s', async action => {
    const old = deferred<Account>()
    getById.mockReturnValueOnce(old.promise)
    const wrapper = mountAccountsView()
    await flushPromises()
    wrapper.getComponent({ name: 'AccountActionMenu' }).vm.$emit('reauth', liteAccount(1))
    const signal = getById.mock.lastCall![1] as AbortSignal
    const modal = wrapper.getComponent({ name: 'ReAuthAccountModal' })
    if (action === 'close') modal.vm.$emit('close')
    if (action === 'filter') wrapper.getComponent({ name: 'AccountTableFilters' }).vm.$emit('update:searchQuery', 'changed')
    if (action === 'page') wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    if (action === 'unmount') wrapper.unmount()
    expect(signal.aborted).toBe(true)
    old.resolve({ ...liteAccount(1), credentials: {} })
    await flushPromises()
    if (action !== 'unmount') expect(modal.props('show')).toBe(false)
    expect(showError).not.toHaveBeenCalled()
  })
})
