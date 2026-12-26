import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ErrorPassthroughRule } from '@/api/admin/errorPassthrough'
import ErrorPassthroughRulesModal from '@/components/admin/ErrorPassthroughRulesModal.vue'

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  toggleEnabled: vi.fn(),
  showError: vi.fn(),
}))
vi.mock('@/api/admin', () => ({ adminAPI: { errorPassthrough: mocks } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: mocks.showError, showSuccess: vi.fn() }) }))

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en: {} }, missingWarn: false })
const rule: ErrorPassthroughRule = {
  id: 8,
  name: 'Fixture rule',
  enabled: true,
  priority: 3,
  error_codes: [429],
  keywords: [],
  match_mode: 'any',
  platforms: [],
  passthrough_code: true,
  response_code: null,
  passthrough_body: true,
  custom_message: null,
  skip_monitoring: false,
  description: null,
  created_at: '',
  updated_at: '',
}

function pending<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

async function mountModal() {
  const wrapper = mount(ErrorPassthroughRulesModal, {
    props: { show: false },
    global: {
      plugins: [i18n],
      stubs: {
        BaseDialog: { props: ['show'], template: '<section v-if="show"><slot /><slot name="footer" /></section>' },
        ConfirmDialog: true,
        Icon: true,
      },
    },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

function toggleButton(wrapper: Awaited<ReturnType<typeof mountModal>>) {
  return wrapper.get('tbody button')
}

beforeEach(() => {
  vi.resetAllMocks()
  mocks.list.mockResolvedValue([{ ...rule }])
})

describe('ErrorPassthroughRulesModal toggle', () => {
  it('uses the enabled value returned by the server, even when it differs from the requested toggle', async () => {
    const request = pending<ErrorPassthroughRule>()
    mocks.toggleEnabled.mockReturnValue(request.promise)
    const wrapper = await mountModal()

    const button = toggleButton(wrapper)
    await button.trigger('click')
    expect(mocks.toggleEnabled).toHaveBeenCalledWith(rule.id, false)
    expect(wrapper.find('tbody tr').classes()).not.toContain('disabled')
    request.resolve({ ...rule, enabled: true })
    await flushPromises()

    expect(wrapper.get('tbody button').classes()).toContain('bg-primary-600')
    expect(wrapper.get('tbody button').element.disabled).toBe(false)
    wrapper.unmount()
  })

  it('disables the pending rule and ignores a repeated click', async () => {
    const request = pending<ErrorPassthroughRule>()
    mocks.toggleEnabled.mockReturnValue(request.promise)
    const wrapper = await mountModal()

    const button = toggleButton(wrapper)
    await button.trigger('click')
    await flushPromises()
    expect(toggleButton(wrapper).element.disabled).toBe(true)
    await toggleButton(wrapper).trigger('click')
    expect(mocks.toggleEnabled).toHaveBeenCalledTimes(1)

    request.resolve({ ...rule, enabled: false })
    await flushPromises()
    expect(toggleButton(wrapper).element.disabled).toBe(false)
    expect(toggleButton(wrapper).classes()).toContain('bg-gray-200')
    wrapper.unmount()
  })

  it('preserves state and reports an error on failure, then allows a retry', async () => {
    mocks.toggleEnabled.mockRejectedValueOnce(new Error('toggle failed'))
      .mockResolvedValueOnce({ ...rule, enabled: false })
    const wrapper = await mountModal()

    await toggleButton(wrapper).trigger('click')
    await flushPromises()
    expect(toggleButton(wrapper).classes()).toContain('bg-primary-600')
    expect(toggleButton(wrapper).element.disabled).toBe(false)
    expect(mocks.showError).toHaveBeenCalledWith('admin.errorPassthrough.failedToToggle')

    await toggleButton(wrapper).trigger('click')
    await flushPromises()
    expect(mocks.toggleEnabled).toHaveBeenCalledTimes(2)
    expect(toggleButton(wrapper).classes()).toContain('bg-gray-200')
    wrapper.unmount()
  })
})
