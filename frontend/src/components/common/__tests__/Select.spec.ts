import { DOMWrapper, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import Select from '../Select.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

let wrapper: ReturnType<typeof mount> | undefined
afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  document.body.innerHTML = ''
  vi.useRealTimers()
  vi.restoreAllMocks()
})

async function openSelect(props: Record<string, unknown> = {}) {
  wrapper = mount(Select, {
    attachTo: document.body,
    props: {
      modelValue: 'gamma',
      searchable: true,
      options: [
        { value: 'alpha', label: 'Alpha' },
        { value: 'beta', label: 'Beta' },
        { value: 'gamma', label: 'Gamma' }
      ],
      ...props
    },
    global: { stubs: { Transition: true } }
  })
  await wrapper.get('button').trigger('click')
  await nextTick()
  return wrapper
}

describe('Select behavior', () => {
  it('closes when disabled and can reopen when enabled again', async () => {
    const w = await openSelect({ modelValue: 'alpha', searchable: false })
    expect(document.body.querySelector('[role="listbox"]')).not.toBeNull()
    await w.setProps({ disabled: true })
    expect(document.body.querySelector('[role="listbox"]')).toBeNull()
    await w.setProps({ disabled: false })
    await w.get('button').trigger('click')
    expect(document.body.querySelector('[role="listbox"]')).not.toBeNull()
  })

  it('focuses non-searchable dropdown and restores focus to trigger on Escape and selection', async () => {
    const w = await openSelect({ modelValue: 'alpha', searchable: false })
    const trigger = w.get<HTMLButtonElement>('button').element
    const listbox = document.body.querySelector<HTMLElement>('[role="listbox"]')!
    expect(document.activeElement).toBe(listbox)

    listbox.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
    await nextTick()
    expect(document.activeElement).toBe(trigger)
    expect(w.emitted('update:modelValue')).toBeUndefined()

    await w.get('button').trigger('click')
    await nextTick()
    const reopened = document.body.querySelector<HTMLElement>('[role="listbox"]')!
    reopened.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowDown', bubbles: true, cancelable: true }))
    reopened.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    await nextTick()
    expect(w.emitted('update:modelValue')).toEqual([['beta']])
    expect(document.activeElement).toBe(trigger)
  })

  it('resets highlight to the first enabled option when filtered or remote options change', async () => {
    const w = await openSelect()
    const input = document.querySelector<HTMLInputElement>('.select-search-input')!
    await new DOMWrapper(input).setValue('alpha')
    input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    await nextTick()
    expect(w.emitted('update:modelValue')).toEqual([['alpha']])

    w.unmount()
    const rw = await openSelect({ modelValue: null, remote: true, options: [] })
    await rw.setProps({
      options: [
        { value: 'group', label: 'Group', kind: 'group', disabled: true },
        { value: 'result', label: 'Result' }
      ]
    })
    document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }))
    await nextTick()
    expect(rw.emitted('update:modelValue')).toEqual([['result']])
  })

  it('flips upward when near the bottom viewport edge', async () => {
    vi.stubGlobal('innerHeight', 500)
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockReturnValue({
      x: 100, y: 440, left: 100, top: 440, right: 260, bottom: 480, width: 160, height: 40,
      toJSON: () => ({})
    } as DOMRect)
    Object.defineProperty(HTMLElement.prototype, 'offsetHeight', { configurable: true, value: 260 })

    await openSelect({ searchable: false })
    await nextTick()
    const dropdown = document.body.querySelector<HTMLElement>('.select-dropdown-portal')!
    expect(dropdown.style.bottom).toBeTruthy()
    expect(dropdown.style.top).toBe('')
    delete (HTMLElement.prototype as any).offsetHeight
  })

  it('emits debounced remote searches, skips local filtering, cancels stale pending search on close, and shows loading text', async () => {
    vi.useFakeTimers()
    const w = await openSelect({ modelValue: null, remote: true, loading: true, options: [] })
    expect(document.body.querySelector('.select-empty')?.textContent).toContain('common.loading')

    await w.setProps({
      loading: false,
      options: [
        { value: 'alpha', label: 'Alpha account' },
        { value: 'beta', label: 'Beta account' }
      ]
    })
    const input = document.querySelector<HTMLInputElement>('.select-search-input')!
    input.value = 'zzz'
    input.dispatchEvent(new Event('input'))
    await nextTick()
    expect(w.emitted('search')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(300)
    expect(w.emitted('search')).toEqual([['zzz']])
    const labels = [...document.body.querySelectorAll('.select-option-label')].map((el) => el.textContent)
    expect(labels).toEqual(['Alpha account', 'Beta account'])

    input.value = 'stale'
    input.dispatchEvent(new Event('input'))
    await nextTick()
    await w.get('button').trigger('click')
    await nextTick()
    await vi.advanceTimersByTimeAsync(300)
    expect(w.emitted('search')).toEqual([['zzz']])
  })
})
