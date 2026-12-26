import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account } from '@/types'
import AccountTestModal from '../AccountTestModal.vue'

const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn(),
}))

vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { getAvailableModels } } }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const account = { id: 42, name: 'Test', platform: 'openai', type: 'apikey' } as Account
const button = '[data-testid="copy-model-id-btn"]'
const feedback = '[data-testid="copy-model-id-feedback"]'

function mountModal() {
  return mount(AccountTestModal, {
    props: { show: true, account },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: {
          props: ['modelValue', 'options'],
          emits: ['update:modelValue'],
          template: `<select :value="modelValue" @change="$emit('update:modelValue', $event.target.value)">
            <option v-for="model in options" :key="model.id" :value="model.id">{{ model.display_name }}</option>
          </select>`,
        },
        Icon: true,
      },
    },
  })
}

enableAutoUnmount(afterEach)

describe('AccountTestModal model ID copy', () => {
  beforeEach(() => {
    getAvailableModels.mockReset().mockResolvedValue([
      { id: 'alpha', display_name: 'First' },
      { id: ' beta ', display_name: 'Second' },
    ])
    copyToClipboard.mockReset().mockResolvedValue(true)
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('copies the selected ID, resets on selection change and clears feedback after two seconds', async () => {
    const wrapper = mountModal()
    await flushPromises()
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    const copy = wrapper.get(button)
    expect(copy.attributes('disabled')).toBeUndefined()
    expect(copy.attributes()).toMatchObject({ type: 'button', title: 'common.copy', 'aria-label': 'common.copy' })
    await copy.trigger('click')
    await flushPromises()
    expect(copyToClipboard).toHaveBeenCalledWith('alpha', 'common.copiedToClipboard')
    expect(wrapper.get(feedback).text()).toBe('common.copiedToClipboard')
    expect(wrapper.get(feedback).attributes()).toMatchObject({ role: 'status', 'aria-live': 'polite' })

    await wrapper.get('select').setValue(' beta ')
    expect(wrapper.find(feedback).exists()).toBe(false)
    await copy.trigger('click')
    await flushPromises()
    expect(copyToClipboard).toHaveBeenLastCalledWith('beta', 'common.copiedToClipboard')
    await vi.advanceTimersByTimeAsync(1999)
    expect(wrapper.get(feedback).text()).toBe('common.copiedToClipboard')
    await vi.advanceTimersByTimeAsync(1)
    expect(wrapper.find(feedback).exists()).toBe(false)
  })

  it.each(['false', 'reject'])('shows localized failure on %s', async (failure) => {
    if (failure === 'false') copyToClipboard.mockResolvedValueOnce(false)
    else copyToClipboard.mockRejectedValueOnce(new Error('Unavailable'))
    const wrapper = mountModal()
    await flushPromises()
    await wrapper.get(button).trigger('click')
    await flushPromises()
    expect(wrapper.get(feedback).text()).toBe('common.copyFailed')
  })

  it.each(['empty list', 'empty ID', 'blank ID', 'loading'])('guards forced clicks for %s', async (state) => {
    if (state === 'loading') getAvailableModels.mockReturnValueOnce(new Promise(() => {}))
    else if (state === 'empty list') getAvailableModels.mockResolvedValueOnce([])
    else getAvailableModels.mockResolvedValueOnce([{ id: state === 'blank ID' ? '   ' : '' }])
    const wrapper = mountModal()
    await flushPromises()
    if (state === 'loading') {
      wrapper.getComponent('select').vm.$emit('update:modelValue', 'stale')
      await wrapper.vm.$nextTick()
    }
    const copy = wrapper.get(button)
    expect(copy.attributes('disabled')).toBeDefined()
    copy.element.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    await flushPromises()
    expect(copyToClipboard).not.toHaveBeenCalled()
    expect(wrapper.find(feedback).exists()).toBe(false)
  })

  it.each(['close', 'account', 'model', 'retry'])('ignores a late copy result after %s', async (change) => {
    let finish!: (ok: boolean) => void
    copyToClipboard.mockReturnValueOnce(new Promise<boolean>(resolve => { finish = resolve }))
    const wrapper = mountModal()
    await flushPromises()
    await wrapper.get(button).trigger('click')
    if (change === 'close') await wrapper.setProps({ show: false })
    if (change === 'account') await wrapper.setProps({ account: { ...account, id: 43 } })
    if (change === 'model') await wrapper.get('select').setValue(' beta ')
    if (change === 'retry') await wrapper.get(button).trigger('click')
    await flushPromises()
    finish(false)
    await flushPromises()
    if (change === 'retry') expect(wrapper.get(feedback).text()).toBe('common.copiedToClipboard')
    else expect(wrapper.find(feedback).exists()).toBe(false)
  })
})
