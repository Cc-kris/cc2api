import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import PricingEntryCard from '../PricingEntryCard.vue'
import type { PricingFormEntry } from '../types'
import channelsAPI from '@/api/admin/channels'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

vi.mock('@/api/admin/channels', () => ({
  default: { getModelDefaultPricing: vi.fn() },
  BillingMode: undefined
}))

const getPricing = vi.mocked(channelsAPI.getModelDefaultPricing)
function makeEntry(over: Partial<PricingFormEntry> = {}): PricingFormEntry {
  return {
    models: [], billing_mode: 'token', input_price: null, output_price: null,
    cache_write_price: null, cache_write_1h_price: null, cache_read_price: null,
    image_input_price: null, image_output_price: null, per_request_price: null,
    intervals: [], ...over
  } as PricingFormEntry
}
function mountCard(entry = makeEntry(), showImageInputPrice = true) {
  return mount(PricingEntryCard, {
    props: { entry, platform: 'openai', showImageInputPrice },
    global: { stubs: { Icon: true, Select: true, ModelTagInput: true, IntervalRow: true } }
  })
}
async function updateModels(wrapper: ReturnType<typeof mountCard>, models: string[]) {
  await wrapper.findComponent({ name: 'ModelTagInput' }).vm.$emit('update:models', models)
}
const pricing = { found: true, input_price: 0.000001, output_price: 0.000002, cache_write_price: 0.000003, cache_read_price: 0.000004, image_input_price: 0.000005, image_output_price: 0.000006 }

beforeEach(() => { vi.clearAllMocks() })

describe('PricingEntryCard default pricing autofill', () => {
  it('fills the single new model and only shows image input price when enabled', async () => {
    getPricing.mockResolvedValue(pricing as never)
    const wrapper = mountCard()
    await updateModels(wrapper, ['gpt-test'])
    await vi.waitFor(() => expect(wrapper.emitted('update')).toHaveLength(2))
    const updated = wrapper.emitted('update')![1][0] as PricingFormEntry
    expect(getPricing).toHaveBeenCalledWith('gpt-test')
    expect(updated.input_price).toBe(1)
    expect(updated.image_input_price).toBe(5)

    getPricing.mockResolvedValue(pricing as never)
    const hidden = mountCard(makeEntry(), false)
    await updateModels(hidden, ['gpt-test'])
    await vi.waitFor(() => expect(hidden.emitted('update')).toHaveLength(2))
    expect(hidden.emitted('update')![1][0]).not.toHaveProperty('image_input_price', 5)
  })

  it('does not request pricing for multi-adds or entries that already had models', async () => {
    const empty = mountCard()
    await updateModels(empty, ['a', 'b'])
    expect(getPricing).not.toHaveBeenCalled()
    expect((empty.emitted('update')![0][0] as PricingFormEntry).input_price).toBeNull()

    const existing = mountCard(makeEntry({ models: ['a'], input_price: 3 }))
    await updateModels(existing, ['a', 'b'])
    expect(getPricing).not.toHaveBeenCalled()
    expect(existing.emitted('update')![0][0]).toMatchObject({ models: ['a', 'b'], input_price: 3 })
  })

  it.each([
    'input_price', 'output_price', 'cache_write_price', 'cache_write_1h_price', 'cache_read_price',
    'image_input_price', 'image_output_price', 'per_request_price'
  ] as const)('does not overwrite existing %s', async (field) => {
    const entry = makeEntry({ [field]: 2 } as Partial<PricingFormEntry>)
    const wrapper = mountCard(entry)
    await updateModels(wrapper, ['a'])
    expect(getPricing).not.toHaveBeenCalled()
    expect(wrapper.emitted('update')![0][0]).toMatchObject({ [field]: 2 })
  })

  it('treats explicit zero and priced intervals as existing prices', async () => {
    for (const entry of [
      makeEntry({ input_price: 0 }),
      makeEntry({ intervals: [{ input_price: 0, input_multiplier: null } as never] })
    ]) {
      const wrapper = mountCard(entry)
      await updateModels(wrapper, ['a'])
      expect(getPricing).not.toHaveBeenCalled()
    }
  })

  it('treats whitespace and empty strings as empty, but found=false and errors preserve model updates', async () => {
    getPricing.mockResolvedValue(pricing as never)
    const wrapper = mountCard(makeEntry({ input_price: '', output_price: '   ' } as never))
    await updateModels(wrapper, ['a'])
    await vi.waitFor(() => expect(wrapper.emitted('update')).toHaveLength(2))

    getPricing.mockResolvedValue({ found: false } as never)
    const notFound = mountCard()
    await updateModels(notFound, ['b'])
    await vi.waitFor(() => expect(getPricing).toHaveBeenCalledTimes(2))
    expect(notFound.emitted('update')).toHaveLength(1)
    expect(notFound.emitted('update')![0][0]).toMatchObject({ models: ['b'], input_price: null })

    getPricing.mockRejectedValue(new Error('offline'))
    const failed = mountCard()
    await updateModels(failed, ['c'])
    await vi.waitFor(() => expect(getPricing).toHaveBeenCalledTimes(3))
    expect(failed.emitted('update')).toHaveLength(1)
  })

  it('drops stale requests after a manual price edit or a subsequent model update', async () => {
    let resolve!: (value: never) => void
    getPricing.mockReturnValue(new Promise((r) => { resolve = r }) as never)
    const wrapper = mountCard()
    await updateModels(wrapper, ['a'])
    const priceInput = wrapper.find('input[type="number"]')
    ;(priceInput.element as HTMLInputElement).value = '7'
    await priceInput.trigger('input')
    resolve(pricing as never)
    await Promise.resolve()
    expect(wrapper.emitted('update')!.at(-1)![0]).toMatchObject({ input_price: '7', models: ['a'] })

    getPricing.mockReturnValue(new Promise((r) => { resolve = r }) as never)
    const second = mountCard()
    await updateModels(second, ['a'])
    await updateModels(second, ['a', 'b'])
    resolve(pricing as never)
    await Promise.resolve()
    expect(second.emitted('update')).toHaveLength(2)
    expect(second.emitted('update')!.at(-1)![0]).toMatchObject({ models: ['a', 'b'], input_price: null })
  })
})
