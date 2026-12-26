import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { adminAPI } from '@/api/admin'
import type { Proxy } from '@/types'
import ProxySelector from '../ProxySelector.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: { proxies: { testProxy: vi.fn() } }
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key })
}))

enableAutoUnmount(afterEach)

const testProxy = vi.mocked(adminAPI.proxies.testProxy)
type TestResult = Awaited<ReturnType<typeof testProxy>>

function deferredResult() {
  let resolve!: (result: TestResult) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<TestResult>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

function success(latency_ms: number): TestResult {
  return { success: true, message: 'OK', latency_ms }
}

async function openSelector(...ids: number[]) {
  const proxies: Proxy[] = ids.map((id) => ({
    id,
    name: `Proxy #${id}`,
    protocol: 'http',
    host: `proxy-${id}.test`,
    port: 8080,
    username: null,
    status: 'active',
    created_at: '',
    updated_at: ''
  }))
  const wrapper = mount(ProxySelector, {
    props: { modelValue: null, proxies },
    global: { stubs: { Icon: true } }
  })
  await wrapper.get('.select-trigger').trigger('click')

  const row = (id: number) => wrapper.findAll('.select-option').find((option) =>
    option.find('.font-medium').exists() && option.get('.font-medium').text() === `Proxy #${id}`
  )!

  return {
    batch: wrapper.get<HTMLButtonElement>('.batch-test-btn'),
    button: (id: number) => row(id).get<HTMLButtonElement>('.test-btn'),
    successBadge: (id: number) => row(id).find('.bg-emerald-100'),
    failureBadge: (id: number) => row(id).find('.bg-red-100')
  }
}

// Dispatch directly to exercise the handler even when the button is disabled.
function dispatchClick(button: HTMLButtonElement) {
  button.dispatchEvent(new MouseEvent('click', { bubbles: true }))
}

describe('ProxySelector batch test (V09-AC166)', () => {
  afterEach(() => testProxy.mockReset())

  it('skips an in-flight individual test across batches and leaves its guard to the original request', async () => {
    const first = deferredResult()
    const second = deferredResult()
    const third = deferredResult()
    const repeatSecond = deferredResult()
    const repeatThird = deferredResult()
    testProxy
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise)
      .mockReturnValueOnce(third.promise)
      .mockReturnValueOnce(repeatSecond.promise)
      .mockReturnValueOnce(repeatThird.promise)
    const { batch, button, successBadge, failureBadge } = await openSelector(1, 2, 3)

    await button(1).trigger('click')
    await batch.trigger('click')
    expect(testProxy.mock.calls).toEqual([[1], [2], [3]])
    expect(batch.element.disabled).toBe(true)

    second.resolve(success(22))
    third.reject({ response: { data: { detail: 'Proxy refused the connection' } } })
    await flushPromises()

    expect(batch.element.disabled).toBe(false)
    expect(successBadge(2).text()).toBe('22ms')
    expect(failureBadge(3).text()).toBe('admin.proxies.testFailed')
    expect(button(1).element.disabled).toBe(true)
    expect(button(1).find('.animate-spin').exists()).toBe(true)
    expect(successBadge(1).exists()).toBe(false)
    expect(failureBadge(1).exists()).toBe(false)

    dispatchClick(button(1).element)
    await batch.trigger('click')
    expect(testProxy.mock.calls).toEqual([[1], [2], [3], [2], [3]])
    repeatSecond.resolve(success(24))
    repeatThird.resolve(success(34))
    await flushPromises()
    expect(batch.element.disabled).toBe(false)
    expect(button(1).element.disabled).toBe(true)
    expect(successBadge(1).exists()).toBe(false)

    first.resolve(success(11))
    await flushPromises()
    expect(successBadge(1).text()).toBe('11ms')
    expect(button(1).element.disabled).toBe(false)
    expect(button(1).find('.animate-spin').exists()).toBe(false)
  })

  it('guards batch reentry and individual tests while a batch is pending', async () => {
    const first = deferredResult()
    const second = deferredResult()
    testProxy.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)
    const { batch, button, successBadge, failureBadge } = await openSelector(1, 2)

    dispatchClick(batch.element)
    dispatchClick(batch.element) // Reenter before Vue can render the disabled state.
    await flushPromises()
    expect(batch.element.disabled).toBe(true)
    expect(button(1).element.disabled).toBe(true)
    expect(button(2).element.disabled).toBe(true)

    dispatchClick(batch.element)
    dispatchClick(button(1).element)
    await flushPromises()
    expect(testProxy.mock.calls).toEqual([[1], [2]])
    expect(batch.element.disabled).toBe(true)
    expect(button(1).element.disabled).toBe(true)
    expect(button(2).element.disabled).toBe(true)

    first.resolve(success(11))
    await flushPromises()
    expect(successBadge(1).text()).toBe('11ms')
    expect(button(1).element.disabled).toBe(false)
    expect(button(2).element.disabled).toBe(true)
    expect(batch.element.disabled).toBe(true)

    second.resolve({ success: false, message: 'Unreachable' })
    await flushPromises()
    expect(failureBadge(2).text()).toBe('admin.proxies.testFailed')
    expect(successBadge(1).text()).toBe('11ms')
    expect(button(2).element.disabled).toBe(false)
    expect(batch.element.disabled).toBe(false)
  })

  it('deduplicates rapid individual clicks and holds the guard until the original request settles', async () => {
    const request = deferredResult()
    testProxy.mockReturnValueOnce(request.promise)
    const { button, successBadge } = await openSelector(1)
    const individual = button(1)

    dispatchClick(individual.element)
    dispatchClick(individual.element)
    await flushPromises()
    expect(testProxy.mock.calls).toEqual([[1]])
    expect(individual.element.disabled).toBe(true)
    expect(individual.find('.animate-spin').exists()).toBe(true)
    expect(successBadge(1).exists()).toBe(false)

    request.resolve(success(11))
    await flushPromises()
    expect(individual.element.disabled).toBe(false)
    expect(successBadge(1).text()).toBe('11ms')
  })

  it('keeps existing and new results when batch requests reject without a response', async () => {
    const retest = deferredResult()
    const second = deferredResult()
    const third = deferredResult()
    const fourth = deferredResult()
    testProxy
      .mockResolvedValueOnce(success(11))
      .mockReturnValueOnce(retest.promise)
      .mockReturnValueOnce(second.promise)
      .mockReturnValueOnce(third.promise)
      .mockReturnValueOnce(fourth.promise)
    const { batch, button, successBadge, failureBadge } = await openSelector(1, 2, 3, 4)

    await button(1).trigger('click')
    await flushPromises()
    expect(successBadge(1).text()).toBe('11ms')

    await button(1).trigger('click')
    await batch.trigger('click')
    expect(testProxy.mock.calls).toEqual([[1], [1], [2], [3], [4]])
    second.resolve(success(22))
    third.reject(new Error('Offline'))
    await flushPromises()
    expect(batch.element.disabled).toBe(true)
    fourth.reject(null)
    await flushPromises()

    expect(batch.element.disabled).toBe(false)
    expect(button(1).element.disabled).toBe(true)
    expect(button(3).element.disabled).toBe(false)
    expect(button(4).element.disabled).toBe(false)
    expect(successBadge(1).text()).toBe('11ms')
    expect(successBadge(2).text()).toBe('22ms')
    expect(failureBadge(3).text()).toBe('admin.proxies.testFailed')
    expect(failureBadge(4).text()).toBe('admin.proxies.testFailed')

    retest.resolve(success(15))
    await flushPromises()
    expect(successBadge(1).text()).toBe('15ms')
    expect(button(1).element.disabled).toBe(false)
  })
})
