import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import SyncFromCrsModal from '../SyncFromCrsModal.vue'

const mocks = vi.hoisted(() => ({ sync: vi.fn(), preview: vi.fn(), showError: vi.fn(), showSuccess: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { syncFromCrs: mocks.sync, previewFromCrs: mocks.preview } } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: mocks.showError, showSuccess: mocks.showSuccess }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.resetAllMocks()
  mocks.preview.mockResolvedValue({ new_accounts: [], existing_accounts: [] })
})

const result = { created: 0, updated: 1, skipped: 0, failed: 0, items: [] }
const pending = () => {
  let resolve!: (value: typeof result) => void
  let reject!: (error: unknown) => void
  const promise = new Promise<typeof result>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

function dialog() {
  return mount(SyncFromCrsModal, {
    props: { show: true },
    global: { stubs: {
      BaseDialog: { props: ['show'], emits: ['close'], template: '<div v-if="show"><button class="dialog-close" @click="$emit(\'close\')" /><slot /><slot name="footer" /></div>' },
    } },
  })
}

async function preview(wrapper: ReturnType<typeof dialog>) {
  await wrapper.get('#crs-base-url').setValue('https://example.test')
  await wrapper.get('#crs-username').setValue('test')
  await wrapper.get('#crs-password').setValue('synthetic')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  return wrapper.get('button.btn-primary')
}

describe('SyncFromCrsModal T37', () => {
  it('passes 180s and a live abort signal, avoiding duplicate requests', async () => {
    const request = pending()
    mocks.sync.mockReturnValue(request.promise)
    const wrapper = dialog()
    const sync = await preview(wrapper)
    await sync.trigger('click')
    await sync.trigger('click')
    expect(mocks.sync).toHaveBeenCalledTimes(1)
    expect(mocks.sync).toHaveBeenCalledWith(expect.objectContaining({ base_url: 'https://example.test', selected_account_ids: [] }), {
      timeout: 180_000, signal: expect.any(AbortSignal),
    })
    expect(mocks.sync.mock.calls[0][1].signal.aborted).toBe(false)
    request.resolve(result)
    await flushPromises()
    expect(wrapper.emitted('synced')).toHaveLength(1)
    expect(mocks.showSuccess).toHaveBeenCalledTimes(1)
  })

  it.each(['close', 'hide', 'unmount'] as const)('aborts on %s without a stale result or error toast', async (action) => {
    const request = pending()
    mocks.sync.mockReturnValue(request.promise)
    const wrapper = dialog()
    await (await preview(wrapper)).trigger('click')
    const signal: AbortSignal = mocks.sync.mock.calls[0][1].signal
    if (action === 'close') {
      await wrapper.get('.dialog-close').trigger('click')
      expect(wrapper.emitted('close')).toHaveLength(1)
      request.resolve(result)
    } else if (action === 'hide') {
      await wrapper.setProps({ show: false })
      request.reject(new Error('late failure'))
    } else {
      wrapper.unmount()
      request.reject(new Error('late failure'))
    }
    expect(signal.aborted).toBe(true)
    await flushPromises()
    expect(wrapper.emitted('synced')).toBeUndefined()
    expect(mocks.showError).not.toHaveBeenCalled()
    expect(mocks.showSuccess).not.toHaveBeenCalled()
  })

  it('does not let a cancelled request clear the next session’s syncing state', async () => {
    const stale = pending()
    const current = pending()
    mocks.sync.mockReturnValueOnce(stale.promise).mockReturnValueOnce(current.promise)
    const wrapper = dialog()
    await (await preview(wrapper)).trigger('click')
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    const sync = await preview(wrapper)
    await sync.trigger('click')
    stale.reject({ name: 'CanceledError' })
    await flushPromises()
    expect(sync.attributes('disabled')).toBeDefined()
    current.reject(new Error('timed out'))
    await flushPromises()
    expect(sync.attributes('disabled')).toBeUndefined()
    expect(mocks.showError).toHaveBeenCalledTimes(1)
    expect(mocks.showError).toHaveBeenCalledWith('timed out')
  })
})
