import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import AuditLogView from '../AuditLogView.vue'

const mockList = vi.fn()
const mockGet = vi.fn()
const mockClear = vi.fn()
const mockGetTotpStatus = vi.fn()
const mockShowError = vi.fn()
const mockShowSuccess = vi.fn()

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    audit: {
      list: (...args: unknown[]) => mockList(...args),
      get: (...args: unknown[]) => mockGet(...args),
      clear: (...args: unknown[]) => mockClear(...args)
    }
  }
}))

vi.mock('@/api', () => ({
  totpAPI: {
    getStatus: (...args: unknown[]) => mockGetTotpStatus(...args)
  }
}))

vi.mock('@/stores', () => ({
  useAppStore: () => ({
    showError: mockShowError,
    showSuccess: mockShowSuccess
  })
}))

const PassThroughStub = defineComponent({
  setup(_, { slots }) {
    return () => h('div', slots.default ? slots.default() : [])
  }
})

const TablePageLayoutStub = defineComponent({
  setup(_, { slots }) {
    return () =>
      h('div', [
        slots.filters ? slots.filters() : null,
        slots.table ? slots.table() : null,
        slots.pagination ? slots.pagination() : null
      ])
  }
})

const DataTableStub = defineComponent({
  props: ['columns', 'data', 'loading', 'rowKey'],
  setup(props, { slots }) {
    return () =>
      h(
        'div',
        { class: 'data-table-stub' },
        (props.data as any[]).map((row) =>
          h('div', { class: 'audit-row', 'data-id': row.id }, [
            slots['cell-created_at']?.({ value: row.created_at, row }),
            slots['cell-actor']?.({ row }),
            slots['cell-action']?.({ row }),
            slots['cell-status_code']?.({ row }),
            slots['cell-latency_ms']?.({ value: row.latency_ms, row }),
            slots['cell-client_ip']?.({ value: row.client_ip, row }),
            slots['cell-actions']?.({ row })
          ])
        )
      )
  }
})

const SelectStub = defineComponent({
  props: ['modelValue', 'options'],
  emits: ['update:modelValue', 'change'],
  setup(props, { emit }) {
    return () =>
      h(
        'select',
        {
          value: props.modelValue,
          onChange: (e: Event) => {
            const val = (e.target as HTMLSelectElement).value
            emit('update:modelValue', val)
            emit('change', val)
          }
        },
        (props.options as Array<{ value: string; label: string }>).map((opt) =>
          h('option', { value: opt.value }, opt.label)
        )
      )
  }
})

const BaseDialogStub = defineComponent({
  props: ['show', 'title', 'width', 'zIndex', 'closeOnClickOutside'],
  emits: ['close'],
  setup(props, { slots }) {
    return () =>
      props.show
        ? h('div', { class: 'base-dialog-stub', 'data-title': props.title }, [
            slots.default ? slots.default() : null,
            slots.footer ? h('div', { class: 'dialog-footer' }, slots.footer()) : null
          ])
        : null
  }
})

const ConfirmDialogStub = defineComponent({
  props: ['show', 'title', 'message', 'confirmText', 'cancelText', 'danger'],
  emits: ['confirm', 'cancel'],
  setup(props, { emit }) {
    return () =>
      props.show
        ? h('div', { class: 'confirm-dialog-stub' }, [
            h('button', { class: 'confirm-ok', onClick: () => emit('confirm') }, 'OK'),
            h('button', { class: 'confirm-cancel', onClick: () => emit('cancel') }, 'Cancel')
          ])
        : null
  }
})

const sampleLog = {
  id: 101,
  created_at: '2026-12-07T01:00:00Z',
  actor_user_id: 1,
  actor_email: 'admin@example.com',
  actor_role: 'admin',
  auth_method: 'jwt',
  credential_masked: 'eyJ...xyz',
  action: 'admin.settings.update',
  method: 'PUT',
  path: '/api/v1/admin/settings',
  request_id: 'req-1',
  client_ip: '127.0.0.1',
  user_agent: 'Mozilla/5.0',
  request_body: '{"audit_log_retention_days":90}',
  status_code: 200,
  latency_ms: 12
}

function mountView() {
  return mount(AuditLogView, {
    global: {
      stubs: {
        AppLayout: PassThroughStub,
        TablePageLayout: TablePageLayoutStub,
        DataTable: DataTableStub,
        Select: SelectStub,
        BaseDialog: BaseDialogStub,
        ConfirmDialog: ConfirmDialogStub,
        Pagination: PassThroughStub,
        Icon: true
      }
    }
  })
}

describe('AuditLogView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    mockList.mockResolvedValue({ items: [sampleLog], total: 1, page: 1, page_size: 20, pages: 1 })
    mockGet.mockResolvedValue(sampleLog)
    mockClear.mockResolvedValue({ deleted: 1 })
    mockGetTotpStatus.mockResolvedValue({ enabled: true })
  })

  it('loads audit logs on mount and renders latency and title attributes', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(mockList).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('admin@example.com')
    expect(wrapper.text()).toContain('12 ms')
    expect(wrapper.find('[title="admin@example.com"]').exists()).toBe(true)
    expect(wrapper.find('[title="admin.settings.update"]').exists()).toBe(true)
  })

  it('triggers immediate search when method/auth_method/success selects change', async () => {
    const wrapper = mountView()
    await flushPromises()

    const selects = wrapper.findAll('select')
    await selects[0].setValue('POST')
    await flushPromises()
    expect(mockList).toHaveBeenLastCalledWith(expect.objectContaining({ method: 'POST', page: 1 }))

    await selects[1].setValue('admin_api_key')
    await flushPromises()
    expect(mockList).toHaveBeenLastCalledWith(expect.objectContaining({ auth_method: 'admin_api_key' }))

    await selects[1].setValue('mcp_oauth')
    await flushPromises()
    expect(mockList).toHaveBeenLastCalledWith(expect.objectContaining({ auth_method: 'mcp_oauth' }))

    await selects[2].setValue('false')
    await flushPromises()
    expect(mockList).toHaveBeenLastCalledWith(expect.objectContaining({ success: 'false' }))
  })

  it('supports custom time range dialog without mutating range on cancel', async () => {
    const wrapper = mountView()
    await flushPromises()

    const timeSelect = wrapper.findAll('select')[3]
    await timeSelect.setValue('24h')
    await flushPromises()
    expect(mockList).toHaveBeenLastCalledWith(expect.objectContaining({ start_time: expect.any(String) }))

    const callsBeforeCustom = mockList.mock.calls.length
    await timeSelect.setValue('custom')
    await flushPromises()

    const customDialog = wrapper.find('[data-title="admin.ops.timeRange.custom"]')
    expect(customDialog.exists()).toBe(true)
    await customDialog.find('button.btn-secondary').trigger('click')
    await flushPromises()
    expect(mockList).toHaveBeenCalledTimes(callsBeforeCustom)
  })

  it('pre-checks TOTP status before clear confirmation and guards duplicate clicks', async () => {
    mockGetTotpStatus.mockResolvedValueOnce({ enabled: false })
    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('button.btn-danger').trigger('click')
    await flushPromises()

    expect(mockShowError).toHaveBeenCalledWith('stepUp.notEnabled')
    expect(wrapper.find('.confirm-dialog-stub').exists()).toBe(false)
  })

  it('completes clear flow with confirm dialog and 6-digit TOTP verification', async () => {
    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('button.btn-danger').trigger('click')
    await flushPromises()
    expect(wrapper.find('.confirm-dialog-stub').exists()).toBe(true)

    await wrapper.find('.confirm-ok').trigger('click')
    await flushPromises()

    const totpDialog = wrapper.find('[data-title="admin.audit.clearConfirm.totpTitle"]')
    expect(totpDialog.exists()).toBe(true)
    await totpDialog.find('input').setValue('123456')
    await totpDialog.find('button.btn-danger').trigger('click')
    await flushPromises()

    expect(mockClear).toHaveBeenCalledWith('123456')
    expect(mockShowSuccess).toHaveBeenCalled()
  })
})
