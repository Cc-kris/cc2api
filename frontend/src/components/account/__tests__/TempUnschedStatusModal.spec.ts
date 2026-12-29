import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import TempUnschedStatusModal from '../TempUnschedStatusModal.vue'
import type { Account } from '@/types'

const mocks = vi.hoisted(() => ({
  getTempUnschedulableStatus: vi.fn(),
  recoverState: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn()
}))

vi.mock('@/api/admin', () => ({ adminAPI: { accounts: mocks } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => mocks }))
vi.mock('@/utils/format', () => ({ formatDateTime: () => 'date' }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

enableAutoUnmount(afterEach)
beforeEach(() => vi.clearAllMocks())

function deferred() {
  let resolve!: (value: unknown) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

const active = (message: string) => ({
  active: true,
  state: {
    until_unix: Date.now() / 1000 + 3600,
    error_message: message,
    rule_index: -1
  }
})

async function open() {
  const w = mount(TempUnschedStatusModal, {
    props: { show: false, account: { id: 1, name: 'first' } as Account },
    global: {
      stubs: {
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show"><slot /><slot name="footer" /></div>'
        }
      }
    }
  })
  await w.setProps({ show: true })
  return w
}

describe('temporary unschedulable status requests', () => {
  it('does not let a late response replace the next account status', async () => {
    const old = deferred()
    mocks.getTempUnschedulableStatus
      .mockReturnValueOnce(old.promise)
      .mockResolvedValueOnce(active('current-error'))
    const w = await open()
    await w.setProps({ account: { id: 2, name: 'second' } as Account })
    await flushPromises()
    old.resolve(active('old-error'))
    await flushPromises()
    expect(w.text()).toContain('current-error')
    expect(w.text()).not.toContain('old-error')
  })

  it('keeps recovery disabled while loading a different account', async () => {
    const current = deferred()
    mocks.getTempUnschedulableStatus
      .mockResolvedValueOnce(active('old-error'))
      .mockReturnValueOnce(current.promise)
    const w = await open()
    await flushPromises()
    await w.setProps({ account: { id: 2, name: 'second' } as Account })
    expect(w.get('button.btn-primary').attributes('disabled')).toBeDefined()
    current.resolve(active('current-error'))
    await flushPromises()
    expect(w.get('button.btn-primary').attributes('disabled')).toBeUndefined()
  })

  it('ignores old errors without dismissing the current loading state', async () => {
    const old = deferred()
    const current = deferred()
    mocks.getTempUnschedulableStatus
      .mockReturnValueOnce(old.promise)
      .mockReturnValueOnce(current.promise)
    const w = await open()
    await w.setProps({ show: false })
    await w.setProps({ show: true })
    old.reject(new Error('obsolete'))
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(w.find('.animate-spin').exists()).toBe(true)
    current.resolve({ active: false })
    await flushPromises()
    expect(w.text()).toContain('admin.accounts.tempUnschedulable.notActive')
  })

  it('ignores late response and error after unmount', async () => {
    const pending = deferred()
    mocks.getTempUnschedulableStatus.mockReturnValueOnce(pending.promise)
    const w = await open()
    w.unmount()
    pending.reject(new Error('after-unmount'))
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
  })

  it('R35-01: late recover success from account A does not close, emit, toast, or unlock account B', async () => {
    const recoverA = deferred()
    const recoverB = deferred()
    mocks.getTempUnschedulableStatus
      .mockResolvedValueOnce(active('error-a'))
      .mockResolvedValueOnce(active('error-b'))
    mocks.recoverState
      .mockReturnValueOnce(recoverA.promise)
      .mockReturnValueOnce(recoverB.promise)

    const w = await open()
    await flushPromises()

    await w.get('button.btn-primary').trigger('click')
    expect(mocks.recoverState).toHaveBeenCalledWith(1)

    await w.setProps({ account: { id: 2, name: 'second' } as Account })
    await flushPromises()
    expect(w.get('button.btn-primary').attributes('disabled')).toBeUndefined()

    await w.get('button.btn-primary').trigger('click')
    expect(mocks.recoverState).toHaveBeenCalledWith(2)
    expect(w.get('button.btn-primary').attributes('disabled')).toBeDefined()

    recoverA.resolve({ id: 1, name: 'first' })
    await flushPromises()
    expect(mocks.showSuccess).not.toHaveBeenCalled()
    expect(w.emitted('reset')).toBeUndefined()
    expect(w.emitted('close')).toBeUndefined()
    expect(w.get('button.btn-primary').attributes('disabled')).toBeDefined()

    recoverB.resolve({ id: 2, name: 'second' })
    await flushPromises()
    expect(mocks.showSuccess).toHaveBeenCalledTimes(1)
    expect(w.emitted('reset')).toEqual([[{ id: 2, name: 'second' }]])
    expect(w.emitted('close')).toHaveLength(1)
  })

  it('R35-02: late recover error after close, switch, or unmount does not toast or pollute resetting', async () => {
    const recoverA = deferred()
    const recoverB = deferred()
    mocks.getTempUnschedulableStatus
      .mockResolvedValueOnce(active('error-a'))
      .mockResolvedValueOnce(active('error-b'))
    mocks.recoverState
      .mockReturnValueOnce(recoverA.promise)
      .mockReturnValueOnce(recoverB.promise)

    const w = await open()
    await flushPromises()
    await w.get('button.btn-primary').trigger('click')

    await w.setProps({ account: { id: 2, name: 'second' } as Account })
    await flushPromises()
    await w.get('button.btn-primary').trigger('click')

    recoverA.reject(new Error('late-a-error'))
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(w.get('button.btn-primary').attributes('disabled')).toBeDefined()

    w.unmount()
    recoverB.reject(new Error('after-unmount-b'))
    await flushPromises()
    expect(mocks.showError).not.toHaveBeenCalled()
  })
})
