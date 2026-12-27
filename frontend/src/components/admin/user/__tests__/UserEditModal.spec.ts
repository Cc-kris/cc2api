import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import UserEditModal from '../UserEditModal.vue'

const updateUserMock = vi.fn()
const listTagsMock = vi.fn()
const showSuccessMock = vi.fn()
const showErrorMock = vi.fn()

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    users: {
      update: (...args: any[]) => updateUserMock(...args),
      listTags: (...args: any[]) => listTagsMock(...args)
    },
    userAttributes: {
      updateUserAttributeValues: vi.fn()
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showError: showErrorMock
  })
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard: vi.fn().mockResolvedValue(true)
  })
}))

const stubs = {
  BaseDialog: {
    props: ['show', 'title', 'width'],
    template: '<div v-if="show" class="dialog"><slot /><slot name="footer" /></div>'
  },
  UserAttributeForm: { template: '<div />' },
  Icon: { template: '<i />' },
  Select: {
    props: ['modelValue', 'options'],
    emits: ['update:modelValue'],
    template: '<select :value="modelValue" @change="$emit(\'update:modelValue\', $event.target.value)"><option v-for="opt in options" :key="opt.value" :value="opt.value">{{ opt.label }}</option></select>'
  },
  TotpStepUpDialog: {
    props: ['controller'],
    template: '<div class="step-up-dialog" :data-visible="controller.visible.value" />'
  }
}

describe('UserEditModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    listTagsMock.mockResolvedValue([])
    updateUserMock.mockResolvedValue({ id: 7 })
  })

  it('displays legacy alias role and omits role when unchanged', async () => {
    const wrapper = mount(UserEditModal, {
      props: {
        show: true,
        user: {
          id: 7,
          email: 'op@example.com',
          username: 'op',
          notes: 'old',
          role: 'operator',
          balance: 0,
          concurrency: 2,
          rpm_limit: 0,
          status: 'active',
          allowed_groups: null,
          balance_notify_enabled: false,
          balance_notify_threshold: null,
          balance_notify_extra_emails: [],
          created_at: '',
          updated_at: ''
        }
      },
      global: { stubs }
    })
    await flushPromises()

    const options = wrapper.findAll('select option').map((o) => o.attributes('value'))
    expect(options).toEqual(['operator', 'user', 'admin', 'ops', 'business', 'support'])
    expect((wrapper.find('select').element as HTMLSelectElement).value).toBe('operator')

    await wrapper.find('textarea').setValue('updated note')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(updateUserMock).toHaveBeenCalledTimes(1)
    const [, payload] = updateUserMock.mock.calls[0]
    expect(payload.notes).toBe('updated note')
    expect('role' in payload).toBe(false)
  })

  it('sends new role and retries after step-up when promoting to admin', async () => {
    updateUserMock
      .mockRejectedValueOnce({ code: 'STEP_UP_REQUIRED', message: 'step-up required' })
      .mockResolvedValueOnce({ id: 8, role: 'admin' })

    const wrapper = mount(UserEditModal, {
      props: {
        show: true,
        user: {
          id: 8,
          email: 'u@example.com',
          username: 'u',
          notes: '',
          role: 'user',
          balance: 0,
          concurrency: 1,
          rpm_limit: 0,
          status: 'active',
          allowed_groups: null,
          balance_notify_enabled: false,
          balance_notify_threshold: null,
          balance_notify_extra_emails: [],
          created_at: '',
          updated_at: ''
        }
      },
      global: { stubs }
    })
    await flushPromises()

    await wrapper.find('select').setValue('admin')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    const stepUpCmp = wrapper.findComponent(stubs.TotpStepUpDialog as any)
    const controller = stepUpCmp.props('controller')
    expect(controller.visible.value).toBe(true)

    controller.onVerified()
    await flushPromises()

    expect(updateUserMock).toHaveBeenCalledTimes(2)
    expect(updateUserMock.mock.calls[1][1].role).toBe('admin')
    expect(showSuccessMock).toHaveBeenCalledTimes(1)
  })

  it('allows concurrency=0 (unlimited) and rejects negative or decimal concurrency', async () => {
    const baseUser = {
      id: 9,
      email: 'limit@example.com',
      username: 'limit',
      notes: '',
      role: 'user',
      balance: 0,
      concurrency: 2,
      rpm_limit: 0,
      status: 'active' as const,
      allowed_groups: null,
      balance_notify_enabled: false,
      balance_notify_threshold: null,
      balance_notify_extra_emails: [],
      created_at: '',
      updated_at: ''
    }

    const wrapper = mount(UserEditModal, {
      props: { show: true, user: baseUser },
      global: { stubs }
    })
    await flushPromises()

    const concurrencyInput = wrapper.find('input[type="number"]')
    expect(concurrencyInput.attributes('min')).toBe('0')

    // Negative rejected
    await concurrencyInput.setValue('-1')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateUserMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledWith('admin.users.concurrencyNonNegative')

    // Decimal rejected
    showErrorMock.mockClear()
    await concurrencyInput.setValue('1.5')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateUserMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledWith('admin.users.concurrencyNonNegative')

    // Zero accepted
    showErrorMock.mockClear()
    await concurrencyInput.setValue('0')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateUserMock).toHaveBeenCalledTimes(1)
    expect(updateUserMock.mock.calls[0][1].concurrency).toBe(0)
  })

  it('preserves form draft and does not close modal when update fails', async () => {
    updateUserMock.mockRejectedValueOnce({ message: 'server boom' })

    const wrapper = mount(UserEditModal, {
      props: {
        show: true,
        user: {
          id: 10,
          email: 'draft@example.com',
          username: 'draft',
          notes: 'old note',
          role: 'user',
          balance: 0,
          concurrency: 3,
          rpm_limit: 0,
          status: 'active',
          allowed_groups: null,
          balance_notify_enabled: false,
          balance_notify_threshold: null,
          balance_notify_extra_emails: [],
          created_at: '',
          updated_at: ''
        }
      },
      global: { stubs }
    })
    await flushPromises()

    await wrapper.find('textarea').setValue('kept draft note')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(showErrorMock).toHaveBeenCalledWith('server boom')
    expect(wrapper.emitted('close')).toBeUndefined()
    expect((wrapper.find('textarea').element as HTMLTextAreaElement).value).toBe('kept draft note')
  })
})
