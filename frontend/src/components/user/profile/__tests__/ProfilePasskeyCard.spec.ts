import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import ProfilePasskeyCard from '@/components/user/profile/ProfilePasskeyCard.vue'

const {
  isSupportedMock,
  listMock,
  registerMock,
  renameMock,
  removeMock,
  showSuccessMock,
  showErrorMock
} = vi.hoisted(() => ({
  isSupportedMock: vi.fn(() => true),
  listMock: vi.fn(),
  registerMock: vi.fn(),
  renameMock: vi.fn(),
  removeMock: vi.fn(),
  showSuccessMock: vi.fn(),
  showErrorMock: vi.fn()
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/api', () => ({
  passkeyAPI: {
    isSupported: () => isSupportedMock(),
    list: (...args: any[]) => listMock(...args),
    register: (...args: any[]) => registerMock(...args),
    rename: (...args: any[]) => renameMock(...args),
    remove: (...args: any[]) => removeMock(...args)
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: (...args: any[]) => showSuccessMock(...args),
    showError: (...args: any[]) => showErrorMock(...args)
  })
}))

function mountCard(enabled: boolean) {
  return mount(ProfilePasskeyCard, {
    props: { enabled },
    global: {
      stubs: {
        Icon: { template: '<span />' }
      }
    }
  })
}

describe('ProfilePasskeyCard', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    isSupportedMock.mockReturnValue(true)
    listMock.mockResolvedValue([])
  })

  it('skips loading credentials when passkey feature is disabled', async () => {
    const wrapper = mountCard(false)
    await flushPromises()

    expect(listMock).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('profile.passkey.featureDisabled')
    expect(showErrorMock).not.toHaveBeenCalled()
  })

  it('silences PASSKEY_DISABLED errors by string reason instead of numeric code', async () => {
    listMock.mockRejectedValueOnce({
      code: 403,
      reason: 'PASSKEY_DISABLED',
      message: 'Passkey sign-in is disabled'
    })

    mountCard(true)
    await flushPromises()

    expect(listMock).toHaveBeenCalledTimes(1)
    expect(showErrorMock).not.toHaveBeenCalled()
  })

  it('shows error toast when loading credentials fails with another reason', async () => {
    listMock.mockRejectedValueOnce({
      code: 500,
      reason: 'INTERNAL_ERROR',
      message: 'boom'
    })

    mountCard(true)
    await flushPromises()

    expect(showErrorMock).toHaveBeenCalledWith('profile.passkey.loadFailed')
  })

  it('requires current password to add a passkey and clears form on success', async () => {
    registerMock.mockResolvedValueOnce({
      id: 1,
      name: 'MacBook',
      created_at: '2026-07-28T00:00:00Z',
      backup: true
    })
    listMock
      .mockResolvedValueOnce([])
      .mockResolvedValueOnce([
        { id: 1, name: 'MacBook', created_at: '2026-07-28T00:00:00Z', backup: true }
      ])

    const wrapper = mountCard(true)
    await flushPromises()

    await wrapper.get('button.btn-primary').trigger('click')
    const submitBtn = wrapper.get('form button[type="submit"]')
    expect(submitBtn.attributes('disabled')).toBeDefined()

    await wrapper.get('#passkey-name').setValue('  MacBook  ')
    await wrapper.get('#passkey-add-password').setValue('hunter2')
    expect(submitBtn.attributes('disabled')).toBeUndefined()

    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(registerMock).toHaveBeenCalledWith('MacBook', 'hunter2')
    expect(showSuccessMock).toHaveBeenCalledWith('profile.passkey.added')
    expect(wrapper.find('#passkey-add-password').exists()).toBe(false)
  })

  it('keeps delete dialog open when password verification fails and closes on success', async () => {
    listMock.mockResolvedValueOnce([
      { id: 7, name: 'YubiKey', created_at: '2026-07-28T00:00:00Z', backup: false }
    ])
    removeMock
      .mockRejectedValueOnce({ message: 'Incorrect password' })
      .mockResolvedValueOnce(undefined)

    const wrapper = mountCard(true)
    await flushPromises()

    const deleteTrigger = wrapper
      .findAll('button')
      .find((btn) => btn.text() === 'common.delete')
    expect(deleteTrigger).toBeDefined()
    await deleteTrigger!.trigger('click')

    const confirmBtn = wrapper.get('button.btn-danger')
    expect(confirmBtn.attributes('disabled')).toBeDefined()

    await wrapper.get('#passkey-delete-password').setValue('wrong-pass')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(removeMock).toHaveBeenNthCalledWith(1, 7, 'wrong-pass')
    expect(showErrorMock).toHaveBeenCalledWith('Incorrect password')
    expect(wrapper.find('#passkey-delete-password').exists()).toBe(true)

    await wrapper.get('#passkey-delete-password').setValue('correct-pass')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(removeMock).toHaveBeenNthCalledWith(2, 7, 'correct-pass')
    expect(showSuccessMock).toHaveBeenCalledWith('profile.passkey.deleted')
    expect(wrapper.find('#passkey-delete-password').exists()).toBe(false)
  })
})
