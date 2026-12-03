import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'

import OpenAIFastPolicyUserSelector from '../OpenAIFastPolicyUserSelector.vue'
import en from '@/i18n/locales/en'

const listMock = vi.fn()
const getByIdMock = vi.fn()

vi.mock('@/api/admin', () => ({
  adminAPI: {
    users: {
      list: (...args: unknown[]) => listMock(...args),
      getById: (...args: unknown[]) => getByIdMock(...args)
    }
  }
}))

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en } })

function user(id: number, email: string, status: 'active' | 'disabled' = 'active') {
  return { id, email, status } as any
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function mountSelector(modelValue: number[] = []) {
  return mount(OpenAIFastPolicyUserSelector, {
    props: { modelValue },
    global: { plugins: [i18n] },
    attachTo: document.body
  })
}

describe('OpenAIFastPolicyUserSelector', () => {
  beforeEach(() => {
    listMock.mockReset()
    getByIdMock.mockReset()
    vi.useFakeTimers()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('debounces search input before calling the user list API', async () => {
    listMock.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 10, pages: 0 })
    const wrapper = mountSelector()
    const input = wrapper.find('input')

    await input.setValue('a')
    await input.setValue('al')
    await input.setValue('ali')
    expect(listMock).not.toHaveBeenCalled()

    vi.advanceTimersByTime(300)
    await flushPromises()
    expect(listMock).toHaveBeenCalledTimes(1)
    expect(listMock.mock.calls[0][2]).toEqual({ search: 'ali' })
  })

  it('drops a stale search response that resolves after a newer query', async () => {
    const first = deferred<any>()
    const second = deferred<any>()
    listMock.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
    const wrapper = mountSelector()
    const input = wrapper.find('input')

    await input.setValue('old')
    vi.advanceTimersByTime(300)
    await input.setValue('new')
    vi.advanceTimersByTime(300)

    second.resolve({ items: [user(2, 'new@example.com')], total: 1, page: 1, page_size: 10, pages: 1 })
    await flushPromises()
    first.resolve({ items: [user(1, 'old@example.com')], total: 1, page: 1, page_size: 10, pages: 1 })
    await flushPromises()

    expect(wrapper.text()).toContain('new@example.com')
    expect(wrapper.text()).not.toContain('old@example.com')
  })

  it('hydrates existing IDs with email, keeps unknown IDs as fallback labels, and does not rewrite modelValue', async () => {
    getByIdMock.mockImplementation(async (id: number) => {
      if (id === 5) return user(5, 'known@example.com')
      if (id === 6) return user(6, 'gone@example.com', 'disabled')
      throw new Error('not found')
    })
    const wrapper = mountSelector([5, 6, 99])
    await flushPromises()

    expect(wrapper.text()).toContain('known@example.com')
    expect(wrapper.text()).toContain('gone@example.com')
    expect(wrapper.text()).toContain('User #99')
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
  })

  it('labels a deleted user chip as Deleted and keeps the removal control', async () => {
    getByIdMock.mockRejectedValue(new Error('not found'))
    const wrapper = mountSelector([99])
    await flushPromises()

    const chip = wrapper.find('[data-user-id="99"]')
    expect(chip.exists()).toBe(true)
    expect(chip.text()).toContain('User #99')
    expect(chip.text()).toContain('(Deleted)')
    expect(chip.find('button[aria-label]').exists()).toBe(true)
  })

  it('deduplicates selections and removes a chip through update:modelValue', async () => {
    listMock.mockResolvedValue({ items: [user(7, 'pick@example.com')], total: 1, page: 1, page_size: 10, pages: 1 })
    const wrapper = mountSelector([7])
    const input = wrapper.find('input')
    await input.setValue('pick')
    vi.advanceTimersByTime(300)
    await flushPromises()

    const option = wrapper.findAll('[role="option"]')[0]
    expect(option.attributes('disabled')).toBeDefined()

    await wrapper.find('[aria-label]').trigger('click')
    expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([[]])
  })

  it('clears its pending debounce timer on unmount', async () => {
    listMock.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 10, pages: 0 })
    const wrapper = mountSelector()
    await wrapper.find('input').setValue('x')
    wrapper.unmount()

    vi.advanceTimersByTime(300)
    await flushPromises()
    expect(listMock).not.toHaveBeenCalled()
  })
})
