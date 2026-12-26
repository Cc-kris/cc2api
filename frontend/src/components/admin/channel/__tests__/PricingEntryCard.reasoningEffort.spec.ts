import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import PricingEntryCard from '../PricingEntryCard.vue'
import type { PricingFormEntry } from '../types'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key })
  }
})

vi.mock('@/api/admin/channels', () => ({
  default: { getModelDefaultPricing: vi.fn() },
  BillingMode: undefined
}))

function makeEntry(over: Partial<PricingFormEntry> = {}): PricingFormEntry {
  return {
    models: [],
    billing_mode: 'token',
    input_price: null,
    output_price: null,
    cache_write_price: null,
    cache_read_price: null,
    image_output_price: null,
    per_request_price: null,
    intervals: [],
    ...over
  } as PricingFormEntry
}

function mountCard(entry: PricingFormEntry = makeEntry()) {
  return mount(PricingEntryCard, {
    props: { entry, platform: 'openai' },
    global: {
      stubs: {
        Icon: true,
        Select: true,
        ModelTagInput: true,
        IntervalRow: true
      }
    }
  })
}

function inputFor(wrapper: ReturnType<typeof mountCard>, labelKey: string) {
  const label = wrapper.findAll('label').find((el) => el.text() === labelKey)
  if (!label) throw new Error(`label not found: ${labelKey}`)
  const input = label.element.parentElement?.querySelector('input')
  if (!input) throw new Error(`input not found for: ${labelKey}`)
  return input as HTMLInputElement
}

describe('PricingEntryCard native number inputs', () => {
  it.each(['token', 'image', 'per_request', 'per_second'] as const)('does not clear prices, multipliers or periods on badInput in %s mode', async mode => {
    const entry = makeEntry({
      billing_mode: mode, input_price: '3', image_input_price: '4', per_request_price: '7',
      fast_multiplier: 2, flex_multiplier: 0.5, reasoning_effort_multipliers: { high: 3 },
      time_pricing: { timezone: 'UTC', periods: [{ start_minute: 60, end_minute: 90, multiplier: 2 }] }
    })
    const original = structuredClone(entry)
    const wrapper = mountCard(entry)
    await wrapper.setProps({ showImageInputPrice: true })
    const inputs = wrapper.findAll<HTMLInputElement>('input[type="number"]')
    expect(inputs).toHaveLength(mode === 'token' ? 17 : 1)
    for (const input of inputs) {
      input.element.value = ''
      Object.defineProperty(input.element, 'validity', { configurable: true, value: { badInput: true } })
      await input.trigger('input')
    }
    expect(wrapper.emitted('update')).toBeUndefined()
    expect(wrapper.props('entry')).toEqual(original)
  })

  it('prevents rejected price text from clearing its current value', () => {
    const wrapper = mountCard(makeEntry({ input_price: '3' }))
    const input = wrapper.find<HTMLInputElement>('input[type="number"]')
    const beforeInput = new Event('beforeinput', { bubbles: true, cancelable: true })
    Object.defineProperty(beforeInput, 'data', { value: 'a' })
    expect(input.element.dispatchEvent(beforeInput)).toBe(false)
    expect(wrapper.emitted('update')).toBeUndefined()
    expect(wrapper.props('entry').input_price).toBe('3')
  })

  it('still clears a price on a real empty edit', async () => {
    const wrapper = mountCard(makeEntry({ input_price: '3' }))
    await wrapper.get('input[type="number"]').setValue('')
    expect(wrapper.emitted('update')?.[0]?.[0]).toMatchObject({ input_price: null })
  })
})

describe('PricingEntryCard reasoning effort multipliers', () => {
  it('renders one input for each reasoning effort key', () => {
    const wrapper = mountCard()
    for (const key of ['Low', 'Medium', 'High', 'Xhigh', 'Max']) {
      expect(inputFor(wrapper, `admin.channels.reasoningEffort${key}`).type).toBe('number')
    }
  })

  it('emits high as the number 2 when 2 is entered', async () => {
    const wrapper = mountCard()
    const input = inputFor(wrapper, 'admin.channels.reasoningEffortHigh')
    input.value = '2'
    await input.dispatchEvent(new Event('input'))

    const updates = wrapper.emitted('update')
    expect(updates).toBeTruthy()
    const emitted = updates![updates!.length - 1][0] as PricingFormEntry
    expect(emitted.reasoning_effort_multipliers).toEqual({ high: 2 })
    expect(typeof emitted.reasoning_effort_multipliers?.high).toBe('number')
  })

  it('keeps pricing grids responsive at 768px and 1024px (layout assertion, not a rendered screenshot)', () => {
    const wrapper = mountCard()
    const defaultPriceGrid = wrapper.findAll('.grid').find(grid => grid.classes().includes('lg:grid-cols-6'))
    expect(defaultPriceGrid).toBeDefined()
    expect(defaultPriceGrid!.classes()).toEqual(expect.arrayContaining(['grid-cols-2', 'sm:grid-cols-3', 'lg:grid-cols-6']))

    // Tailwind's sm grid applies at 768px (3 columns); lg switches at 1024px (6 columns).
    const reasoningGrid = wrapper.findAll('.grid').find(grid => grid.classes().includes('sm:grid-cols-5'))
    expect(reasoningGrid).toBeDefined()
    expect(reasoningGrid!.classes()).toEqual(expect.arrayContaining(['grid-cols-2', 'sm:grid-cols-5']))
  })

  it.each(['0', '-1'])('rejects %s without emitting an update', async (value) => {
    const wrapper = mountCard()
    const input = inputFor(wrapper, 'admin.channels.reasoningEffortLow')
    input.value = value
    await input.dispatchEvent(new Event('input'))

    expect(wrapper.emitted('update')).toBeUndefined()
    expect(wrapper.text()).toContain('admin.channels.reasoningEffortMultiplierInvalid')
  })
})
