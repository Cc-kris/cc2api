import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import IntervalRow from '../IntervalRow.vue'
import { validateIntervals, type IntervalFormEntry } from '../types'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

function makeInterval(over: Partial<IntervalFormEntry> = {}): IntervalFormEntry {
  return { min_tokens: 2, max_tokens: 900, tier_label: '', input_price: null, output_price: null, cache_write_price: null, cache_read_price: null, per_request_price: null, sort_order: 0, ...over }
}
function mountRow(mode: 'token' | 'image' | 'per_request', interval = makeInterval()) {
  return mount(IntervalRow, { props: { interval, mode }, global: { stubs: { Icon: true } } })
}
function bound(wrapper: ReturnType<typeof mountRow>, label: 'Min' | 'Max', index: number) {
  return wrapper.findAll('input[type="number"]').at(index)!
}

describe('IntervalRow token bounds', () => {
  it.each(['token', 'image'] as const)('parses both bounds in %s mode', async mode => {
    const wrapper = mountRow(mode)
    for (const [label, value, expected] of [['Min', '1e6', 1000000], ['Max', '2.72e5', 272000], ['Min', '123.9', 123], ['Max', '-0.9', 0], ['Min', '-5', -5]] as const) {
      const input = bound(wrapper, label, label === 'Min' ? 0 : 1)
      ;(input.element as HTMLInputElement).value = value
      await input.trigger('input')
      const emitted = wrapper.emitted('update')!.at(-1)![0] as IntervalFormEntry
      expect(emitted[label === 'Min' ? 'min_tokens' : 'max_tokens']).toBe(expected)
    }
    expect(validateIntervals([makeInterval({ min_tokens: -5 })], 'token')).toMatchObject({ key: 'admin.channels.intervalValidation.negativeMin' })
    expect(Object.is((wrapper.emitted('update')!.at(-2)![0] as IntervalFormEntry).max_tokens, -0)).toBe(false)
  })

  it('wraps the price row and keeps multipliers in a bounded responsive grid (layout assertion)', () => {
    const wrapper = mountRow('token')
    const row = wrapper.get('div')
    expect(row.classes()).toContain('flex-wrap')
    const multipliers = wrapper.get('fieldset')
    expect(multipliers.classes()).toEqual(expect.arrayContaining(['w-full', 'grid-cols-2', 'sm:grid-cols-4']))
  })

  it.each(['token', 'image', 'per_request'] as const)('ignores badInput even when the native value is empty in %s mode', async mode => {
    const interval = makeInterval({ input_price: '3', input_multiplier: '2', per_request_price: '5' })
    const original = { ...interval }
    const wrapper = mountRow(mode, interval)
    const inputs = wrapper.findAll<HTMLInputElement>('input[type="number"]')
    expect(inputs).toHaveLength(mode === 'token' ? 11 : 3)
    for (const input of inputs) {
      input.element.value = ''
      Object.defineProperty(input.element, 'validity', { configurable: true, value: { badInput: true } })
      await input.trigger('input')
    }
    expect(wrapper.emitted('update')).toBeUndefined()
    expect(wrapper.props('interval')).toEqual(original)
  })

  it('preserves the empty min=0 and max=null semantics', async () => {
    const wrapper = mountRow('token')
    for (const [label, expected] of [['Min', 0], ['Max', null]] as const) {
      const input = bound(wrapper, label, label === 'Min' ? 0 : 1)
      ;(input.element as HTMLInputElement).value = ''
      expect((input.element as HTMLInputElement).validity.badInput).toBe(false)
      await input.trigger('input')
      expect(wrapper.emitted('update')!.at(-1)![0]).toMatchObject({ [label === 'Min' ? 'min_tokens' : 'max_tokens']: expected })
    }
  })

  it('prevents rejected text from clearing an existing native number value', async () => {
    const wrapper = mountRow('token', makeInterval({ min_tokens: 2 }))
    const input = bound(wrapper, 'Min', 0)
    const beforeInput = new Event('beforeinput', { bubbles: true, cancelable: true })
    Object.defineProperty(beforeInput, 'data', { value: 'a' })
    expect(input.element.dispatchEvent(beforeInput)).toBe(false)
    expect(wrapper.emitted('update')).toBeUndefined()
    expect(wrapper.props('interval')).toMatchObject({ min_tokens: 2, max_tokens: 900 })
  })

  it.each(['NaN', 'Infinity', '-Infinity', '1e999', 'abc', '100abc'])('ignores invalid native input %s once the browser reports badInput', async value => {
    const wrapper = mountRow('token', makeInterval({ min_tokens: 2, max_tokens: 900 }))
    const input = bound(wrapper, 'Min', 0)
    // Number inputs normalize invalid strings to the empty value in jsdom; override the
    // DOM value getter to exercise the component's actual @input handler with raw text.
    Object.defineProperty(input.element, 'value', { configurable: true, get: () => value, set: () => undefined })
    await input.trigger('input')
    expect(wrapper.emitted('update')).toBeUndefined()
    expect(wrapper.props('interval')).toMatchObject({ min_tokens: 2, max_tokens: 900 })
  })
})
