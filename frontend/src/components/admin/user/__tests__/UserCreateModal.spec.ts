import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { nextTick } from 'vue'
import UserCreateModal from '../UserCreateModal.vue'

const createUserMock = vi.fn()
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
      create: (...args: any[]) => createUserMock(...args)
    }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showError: showErrorMock
  })
}))

const stubs = {
  BaseDialog: {
    props: ['show', 'title', 'width'],
    template: '<div v-if="show" class="dialog"><slot /><slot name="footer" /></div>'
  },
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

describe('UserCreateModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    createUserMock.mockResolvedValue({ id: 1 })
  })

  it('omits balance when left blank and resets balance on reopen', async () => {
    const wrapper = mount(UserCreateModal, {
      props: { show: true },
      global: { stubs }
    })

    await wrapper.find('input[type="email"]').setValue('new@example.com')
    await wrapper.find('input[type="text"]').setValue('secret123')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(createUserMock).toHaveBeenCalledTimes(1)
    const payload = createUserMock.mock.calls[0][0]
    expect(payload.email).toBe('new@example.com')
    expect(payload.role).toBe('user')
    expect('balance' in payload).toBe(false)

    // Fill balance, close, reopen -> balance resets to empty
    await wrapper.find('input[type="number"]').setValue('25')
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await nextTick()
    expect((wrapper.find('input[type="number"]').element as HTMLInputElement).value).toBe('')
  })

  it('preserves explicit zero balance in create payload', async () => {
    const wrapper = mount(UserCreateModal, {
      props: { show: true },
      global: { stubs }
    })

    await wrapper.find('input[type="email"]').setValue('zero@example.com')
    await wrapper.find('input[type="text"]').setValue('secret123')
    await wrapper.find('input[type="number"]').setValue('0')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(createUserMock).toHaveBeenCalledTimes(1)
    expect(createUserMock.mock.calls[0][0].balance).toBe(0)
  })

  it('renders canonical role options and handles step-up cancellation silently', async () => {
    createUserMock.mockRejectedValueOnce({ code: 'STEP_UP_REQUIRED', message: 'step-up required' })

    const wrapper = mount(UserCreateModal, {
      props: { show: true },
      global: { stubs }
    })

    const options = wrapper.findAll('select option').map((o) => o.attributes('value'))
    expect(options).toEqual(['user', 'admin', 'ops', 'business', 'support'])

    await wrapper.find('input[type="email"]').setValue('admin@example.com')
    await wrapper.find('input[type="text"]').setValue('secret123')
    await wrapper.find('select').setValue('admin')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    const stepUpCmp = wrapper.findComponent(stubs.TotpStepUpDialog as any)
    const controller = stepUpCmp.props('controller')
    expect(controller.visible.value).toBe(true)

    controller.onCancel()
    await flushPromises()

    expect(showErrorMock).not.toHaveBeenCalled()
    expect(showSuccessMock).not.toHaveBeenCalled()
    expect(wrapper.emitted('close')).toBeFalsy()
  })
})
