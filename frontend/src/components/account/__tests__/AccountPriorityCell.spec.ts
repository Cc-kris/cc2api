import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import AccountPriorityCell from '../AccountPriorityCell.vue'
import { update } from '@/api/admin/accounts'
import en from '@/i18n/locales/en'
import type { Account } from '@/types'

vi.mock('@/api/admin/accounts', () => ({ update: vi.fn() }))
const fixture = (priority = 100): Account => ({ id: 21, name: 'Fixture', priority }) as Account
const selectors = {
  increment: '[data-testid="account-priority-increment"]',
  decrement: '[data-testid="account-priority-decrement"]',
  value: '[data-testid="account-priority-value"]',
  input: '[data-testid="account-priority-input"]'
}
const mountCell = (priority = 100) => mount(AccountPriorityCell, {
  props: { account: fixture(priority) },
  global: { plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })] }
})
async function edit(wrapper: ReturnType<typeof mountCell>, value: string) {
  await wrapper.get(selectors.value).trigger('click')
  await wrapper.get(selectors.input).setValue(value)
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.useFakeTimers()
  vi.mocked(update).mockReset().mockImplementation(async (_id, payload) => fixture(payload.priority))
})
afterEach(() => vi.useRealTimers())

describe('AccountPriorityCell (V09-AC40)', () => {
  it('merges three increments into one priority-only update after 450ms of inactivity', async () => {
    const wrapper = mountCell()
    for (let i = 0; i < 3; i++) {
      await wrapper.get(selectors.increment).trigger('click')
      await vi.advanceTimersByTimeAsync(100)
    }
    expect(wrapper.get(selectors.value).text()).toBe('103')
    await vi.advanceTimersByTimeAsync(349)
    expect(update).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    expect(vi.mocked(update).mock.calls).toEqual([[21, { priority: 103 }]])
    expect(wrapper.emitted('updated')?.[0]).toEqual([fixture(103)])
    wrapper.unmount()
    expect(update).toHaveBeenCalledTimes(1)
  })

  it.each([
    ['0', 1], ['10000', 9999], ['12.9', 12], [' 345tail ', 345], ['nonsense', 100], ['', 100]
  ])('parses %j as %s using parseInt and clamps on Enter', async (input, expected) => {
    const wrapper = mountCell()
    await edit(wrapper, input)
    await wrapper.get(selectors.input).trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(wrapper.get(selectors.value).text()).toBe(String(expected))
    if (expected === 100) expect(update).not.toHaveBeenCalled()
    else expect(vi.mocked(update).mock.calls).toEqual([[21, { priority: expected }]])
  })

  it('saves on blur and ignores the second Enter/blur and unmount while saving', async () => {
    let resolve!: (value: Account) => void
    vi.mocked(update).mockReturnValue(new Promise(done => { resolve = done }))
    const wrapper = mountCell()
    await edit(wrapper, '200')
    const input = wrapper.get(selectors.input)
    await input.trigger('keydown', { key: 'Enter' })
    await input.trigger('blur')
    expect(wrapper.get(selectors.increment).attributes('disabled')).toBeDefined()
    expect(wrapper.get(selectors.decrement).attributes('disabled')).toBeDefined()
    expect(wrapper.get(selectors.value).attributes('disabled')).toBeDefined()
    wrapper.unmount()
    expect(vi.mocked(update).mock.calls).toEqual([[21, { priority: 200 }]])
    resolve(fixture(200))
    await flushPromises()
    expect(update).toHaveBeenCalledTimes(1)
  })

  it('commits a draft when the input loses focus', async () => {
    const wrapper = mountCell()
    await edit(wrapper, '201')
    await wrapper.get(selectors.input).trigger('blur')
    await flushPromises()
    expect(vi.mocked(update).mock.calls).toEqual([[21, { priority: 201 }]])
  })

  it('Escape cancels both pending steps and typed text and restores the server value', async () => {
    const wrapper = mountCell()
    await wrapper.get(selectors.increment).trigger('click')
    await edit(wrapper, '900')
    await wrapper.get(selectors.input).trigger('keydown', { key: 'Escape' })
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.get(selectors.value).text()).toBe('100')
    wrapper.unmount()
    expect(update).not.toHaveBeenCalled()
  })

  it('supports ArrowUp/ArrowDown without saving until commit and respects the boundaries', async () => {
    const wrapper = mountCell()
    await edit(wrapper, '9999')
    const input = wrapper.get(selectors.input)
    await input.trigger('keydown', { key: 'ArrowUp' })
    expect((input.element as HTMLInputElement).value).toBe('9999')
    await input.trigger('keydown', { key: 'ArrowDown' })
    expect((input.element as HTMLInputElement).value).toBe('9998')
    await input.setValue('invalid')
    await input.trigger('keydown', { key: 'ArrowUp' })
    expect((input.element as HTMLInputElement).value).toBe('101')
    await input.setValue('1')
    await input.trigger('keydown', { key: 'ArrowDown' })
    expect((input.element as HTMLInputElement).value).toBe('1')
    expect(update).not.toHaveBeenCalled()
    await input.trigger('keydown', { key: 'Enter' })
    await flushPromises()
    expect(vi.mocked(update).mock.calls).toEqual([[21, { priority: 1 }]])
  })

  it.each([1, 9999])('disables the outward step at boundary %s without inheriting shared button opacity', async (priority) => {
    const wrapper = mountCell(priority)
    const outward = priority === 1 ? selectors.decrement : selectors.increment
    expect(wrapper.get(outward).attributes('disabled')).toBeDefined()
    expect(wrapper.get(outward).classes()).not.toContain('btn')
    expect(wrapper.get(outward).classes()).toContain('opacity-0')
    await wrapper.get(outward).trigger('click')
    await vi.advanceTimersByTimeAsync(450)
    expect(update).not.toHaveBeenCalled()
  })

  it('rolls back to the latest server value and emits the API error on failure', async () => {
    let reject!: (error: unknown) => void
    vi.mocked(update).mockReturnValue(new Promise((_resolve, fail) => { reject = fail }))
    const wrapper = mountCell()
    await wrapper.get(selectors.increment).trigger('click')
    await vi.advanceTimersByTimeAsync(450)
    await wrapper.setProps({ account: fixture(90) })
    reject(new Error('Fixture update failed'))
    await flushPromises()
    expect(wrapper.get(selectors.value).text()).toBe('90')
    expect(wrapper.emitted('error')).toEqual([['Fixture update failed']])
    wrapper.unmount()
    expect(update).toHaveBeenCalledTimes(1)
  })

  it('flushes pending steps on unmount and clears the debounce timer', async () => {
    const wrapper = mountCell()
    await wrapper.get(selectors.increment).trigger('click')
    wrapper.unmount()
    expect(vi.mocked(update).mock.calls).toEqual([[21, { priority: 101 }]])
    await vi.advanceTimersByTimeAsync(1000)
    expect(update).toHaveBeenCalledTimes(1)
  })

  it('flushes direct input on unmount when editing cancelled a pending timer', async () => {
    const wrapper = mountCell()
    await wrapper.get(selectors.increment).trigger('click')
    await edit(wrapper, '150')
    wrapper.unmount()
    await flushPromises()
    expect(vi.mocked(update).mock.calls).toEqual([[21, { priority: 150 }]])
  })

  it('does not resubmit an acknowledged value when the parent has not updated props yet', async () => {
    const wrapper = mountCell()
    await wrapper.get(selectors.increment).trigger('click')
    await vi.advanceTimersByTimeAsync(450)
    wrapper.unmount()
    expect(update).toHaveBeenCalledTimes(1)
  })

  it('Escape restores the newest server value received during editing', async () => {
    const wrapper = mountCell()
    await edit(wrapper, '120')
    await wrapper.setProps({ account: fixture(110) })
    await wrapper.get(selectors.input).trigger('keydown', { key: 'Escape' })
    expect(wrapper.get(selectors.value).text()).toBe('110')
    wrapper.unmount()
    expect(update).not.toHaveBeenCalled()
  })

  it('tracks external server updates and leaves IME Enter alone', async () => {
    const wrapper = mountCell()
    await wrapper.setProps({ account: fixture(110) })
    expect(wrapper.get(selectors.value).text()).toBe('110')
    await edit(wrapper, '111')
    await wrapper.get(selectors.input).trigger('keydown', { key: 'Enter', isComposing: true })
    expect(wrapper.find(selectors.input).exists()).toBe(true)
    expect(update).not.toHaveBeenCalled()
    await wrapper.get(selectors.input).trigger('keydown', { key: 'Escape' })
  })
})
