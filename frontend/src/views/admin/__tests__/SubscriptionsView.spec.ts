import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import SubscriptionsView from '../SubscriptionsView.vue'

const {
  listSubscriptions,
  revokeSubscription,
  restoreSubscription,
  getAllGroups,
  listUsers,
  searchUsageUsers,
  showSuccess,
  showError
} = vi.hoisted(() => ({
  listSubscriptions: vi.fn(),
  revokeSubscription: vi.fn(),
  restoreSubscription: vi.fn(),
  getAllGroups: vi.fn(),
  listUsers: vi.fn(),
  searchUsageUsers: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    subscriptions: {
      list: listSubscriptions,
      revoke: revokeSubscription,
      restore: restoreSubscription,
      assign: vi.fn(),
      extend: vi.fn(),
      resetQuota: vi.fn()
    },
    groups: { getAll: getAllGroups },
    users: { list: listUsers },
    usage: { searchUsers: searchUsageUsers }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess,
    showError
  })
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

const DataTableStub = {
  props: ['columns', 'data'],
  template: `
    <div>
      <div v-for="row in data" :key="row.id" :data-sub-id="row.id">
        <slot name="cell-expires_at" :row="row" :value="row.expires_at" />
        <slot name="cell-status" :row="row" :value="row.status" />
        <slot name="cell-actions" :row="row" />
      </div>
    </div>
  `
}

const SelectStub = {
  props: ['modelValue', 'options'],
  emits: ['update:modelValue', 'change'],
  template: `
    <select :value="modelValue" @change="$emit('update:modelValue', $event.target.value); $emit('change', $event.target.value)">
      <option v-for="opt in options" :key="String(opt.value)" :value="opt.value">{{ opt.label }}</option>
    </select>
  `
}

const ConfirmDialogStub = {
  props: ['show', 'title', 'message'],
  emits: ['confirm', 'cancel'],
  template: `<div v-if="show" class="confirm-dialog" :data-title="title"><span class="msg">{{ message }}</span><button class="confirm" @click="$emit('confirm')">ok</button></div>`
}

function mountView() {
  return mount(SubscriptionsView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: DataTableStub,
        Select: SelectStub,
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show" class="base-dialog"><slot /><slot name="footer" /></div>'
        },
        ConfirmDialog: ConfirmDialogStub,
        Pagination: true,
        EmptyState: true,
        GroupBadge: true,
        GroupOptionItem: true,
        BulkSubscriptionActionDialog: true,
        Icon: true,
        RouterLink: true,
        Teleport: true
      }
    }
  })
}

function isoOffsetDays(days: number): string {
  const d = new Date()
  d.setHours(12, 0, 0, 0)
  d.setDate(d.getDate() + days)
  return d.toISOString()
}

describe('admin SubscriptionsView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    localStorage.clear()
    getAllGroups.mockResolvedValue([])
    listUsers.mockResolvedValue({ items: [{ id: 101, email: 'alice@example.com', username: 'alice' }], total: 1, pages: 1 })
    searchUsageUsers.mockResolvedValue([{ id: 202, email: 'deleted@example.com', username: 'deleted' }])
    revokeSubscription.mockResolvedValue({ message: 'revoked' })
    restoreSubscription.mockResolvedValue({ id: 2, status: 'active' })
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('shows suspended filter option, expiry badges for today/tomorrow/7d, and restore only on revoked rows', async () => {
    listSubscriptions.mockResolvedValue({
      items: [
        { id: 1, user_id: 1, group_id: 1, status: 'active', expires_at: isoOffsetDays(0), user: { email: 'a@x.com' } },
        { id: 2, user_id: 2, group_id: 1, status: 'revoked', expires_at: isoOffsetDays(1), revoked_at: isoOffsetDays(-1), user: { email: 'b@x.com' } },
        { id: 3, user_id: 3, group_id: 1, status: 'active', expires_at: isoOffsetDays(7), user: { email: 'c@x.com' } }
      ],
      total: 3,
      page: 1,
      page_size: 20,
      pages: 1
    })

    const wrapper = mountView()
    await flushPromises()

    const statusOptions = wrapper.findAll('select')[0].findAll('option').map((o) => o.attributes('value'))
    expect(statusOptions).toContain('suspended')

    expect(wrapper.get('[data-sub-id="1"] [data-test="expiry-badge-today"]').exists()).toBe(true)
    expect(wrapper.get('[data-sub-id="2"] [data-test="expiry-badge-tomorrow"]').exists()).toBe(true)
    expect(wrapper.find('[data-sub-id="3"] [data-test="expiry-badge-today"]').exists()).toBe(false)
    expect(wrapper.find('[data-sub-id="3"] [data-test="expiry-badge-tomorrow"]').exists()).toBe(false)

    // Restore button ONLY on revoked row
    expect(wrapper.find('[data-sub-id="1"] [data-test="restore-subscription-btn"]').exists()).toBe(false)
    expect(wrapper.find('[data-sub-id="2"] [data-test="restore-subscription-btn"]').exists()).toBe(true)

    await wrapper.get('[data-sub-id="2"] [data-test="restore-subscription-btn"]').trigger('click')
    await wrapper.get('.confirm-dialog[data-title="admin.subscriptions.restoreSubscription"] .confirm').trigger('click')
    await flushPromises()
    expect(restoreSubscription).toHaveBeenCalledWith(2)
  })

  it('clears selected user synchronously before debounce fires in assign modal and isolates users.list from usage.searchUsers', async () => {
    vi.useFakeTimers()
    listSubscriptions.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 1 })
    const wrapper = mountView()
    await flushPromises()

    // Open assign modal
    const assignBtn = wrapper.findAll('button').find((b) => b.text().includes('admin.subscriptions.assignSubscription'))!
    await assignBtn.trigger('click')
    await flushPromises()

    const assignInput = wrapper.get('[data-assign-user-search] input')
    await assignInput.trigger('focus')
    await assignInput.setValue('alice')
    await assignInput.trigger('input')
    vi.advanceTimersByTime(300)
    await flushPromises()

    expect(listUsers).toHaveBeenCalledWith(1, 30, {
      search: 'alice',
      sort_by: 'email',
      sort_order: 'asc'
    })
    expect(searchUsageUsers).not.toHaveBeenCalled()

    // Select alice
    await wrapper.get('[data-assign-user-search] button').trigger('click')
    await flushPromises()

    // Modify keyword: selection must clear BEFORE the 300ms debounce timer fires
    await assignInput.setValue('alice2')
    await assignInput.trigger('input')
    // Clear button (rendered v-if="selectedUser") disappears synchronously!
    expect(wrapper.find('[data-assign-user-search] button[type="button"]').exists()).toBe(false)
  })
})
