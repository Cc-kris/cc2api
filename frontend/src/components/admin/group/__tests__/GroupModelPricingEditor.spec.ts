import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { defineComponent, h, reactive, ref } from 'vue'
import { createI18n } from 'vue-i18n'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import GroupsView from '@/views/admin/GroupsView.vue'
import GroupModelPricingEditor from '../GroupModelPricingEditor.vue'

const api = vi.hoisted(() => ({
  list: vi.fn(), create: vi.fn(), update: vi.fn(), getAll: vi.fn(),
  getUsageSummary: vi.fn(), getCapacitySummary: vi.fn(), getModelsListCandidates: vi.fn(),
  showSuccess: vi.fn(), showError: vi.fn(),
}))
const auth = reactive({ isSimpleMode: false, runModePending: false })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => api }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { groups: api } }))

enableAutoUnmount(afterEach)
const localePlugin = (locale: 'en' | 'zh' = 'en') => createI18n({ legacy: false, locale, messages: { en, zh } })
const precise = '0.000002000000000000000000000000017'
const legacy = {
  'gpt-long-model': {
    input: precise,
    output: '0',
    reasoning_effort_multipliers: { high: '1.50000000000000000001', max: '1000000.000000001' },
    intervals: [{ min_tokens: 0, max_tokens: 1000, input: '0', hint: { code: 0 } }],
    extra: { flags: [0, false, null, {}], ratio: 0.125, numericString: '9007199254740993' },
  },
  other: { cache_read: '0', intervals: [], options: { fallback: {} } },
  empty: {},
}
const firstModel = '[data-testid="model-rule"]'
const toggle = (raw: boolean, locale: 'en' | 'zh' = 'en') => {
  const messages = locale === 'zh' ? zh : en
  return raw ? messages.admin.groups.form.modelPricingJson : messages.admin.channels.form.modelPricing
}

function mountEditor(initial = '{}', locale: 'en' | 'zh' = 'en') {
  const value = ref(initial)
  const host = mount(defineComponent({
    setup: () => () => h(GroupModelPricingEditor, {
      modelValue: value.value,
      'onUpdate:modelValue': next => { value.value = next },
    }),
  }), { global: { plugins: [localePlugin(locale)] } })
  const wrapper = host.getComponent(GroupModelPricingEditor)
  const switchMode = async (raw: boolean) => {
    const button = wrapper.findAll('button').find(item => item.text() === toggle(raw, locale))
    expect(button).toBeDefined()
    await button!.trigger('click')
  }
  return { wrapper, value, switchMode }
}

describe('GroupModelPricingEditor', () => {
  it('overlays an interval edit without losing precision, zeroes, unknown fields, or other models', async () => {
    const { wrapper, value } = mountEditor(JSON.stringify(legacy))
    const row = wrapper.get(firstModel)
    expect(row.get<HTMLInputElement>('input[name="input"]').element.value).toBe(precise)
    expect(row.get<HTMLInputElement>('input[name="output"]').element.value).toBe('0')
    expect(row.get<HTMLInputElement>('input[name="effort-max"]').element.value).toBe('1000000.000000001')
    await row.get('[data-testid="pricing-interval"] input[name="input"]').setValue('0.00000123')
    expect(JSON.parse(value.value)).toEqual({
      ...legacy,
      'gpt-long-model': {
        ...legacy['gpt-long-model'],
        intervals: [{ ...legacy['gpt-long-model'].intervals[0], input: '0.00000123' }],
      },
    })
  })

  it('adds, renames, updates and deletes structured models and intervals, ending with an empty map', async () => {
    const { wrapper, value, switchMode } = mountEditor('')
    await wrapper.get('[data-testid="new-model"]').setValue('model-a')
    await wrapper.get('[data-testid="add-model"]').trigger('click')
    await wrapper.get('[data-testid="model-name"]').setValue('model-b')
    await wrapper.get('input[name="output"]').setValue('0')
    await wrapper.get('input[name="effort-low"]').setValue('2.0000000000000001')
    await wrapper.get('[data-testid="add-interval"]').trigger('click')
    await wrapper.get('input[name="max_tokens"]').setValue('4096')
    await wrapper.get('[data-testid="pricing-interval"] input[name="cache_read"]').setValue('0.000003')
    expect(JSON.parse(value.value)).toEqual({
      'model-b': {
        output: '0',
        reasoning_effort_multipliers: { low: '2.0000000000000001' },
        intervals: [{ min_tokens: 0, max_tokens: 4096, cache_read: '0.000003' }],
      },
    })
    await wrapper.get('[data-testid="delete-interval"]').trigger('click')
    expect(JSON.parse(value.value)['model-b'].intervals).toEqual([])
    await wrapper.get('[data-testid="delete-model"]').trigger('click')
    expect(value.value).toBe('{}')
    await switchMode(true)
    expect(wrapper.get('textarea').element.value).toBe('{}')
  })

  it('keeps invalid structured drafts and raw input recoverable, with bilingual validation', async () => {
    const { wrapper, value, switchMode } = mountEditor(JSON.stringify(legacy), 'zh')
    await wrapper.get('input[name="effort-high"]').setValue('0')
    expect(wrapper.get('[role="alert"]').text()).toContain(zh.admin.channels.reasoningEffortMultiplierInvalid)
    expect(JSON.parse(value.value).other).toEqual(legacy.other)
    await wrapper.get('input[name="effort-high"]').setValue('3')
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    await switchMode(true)
    const raw = wrapper.get('textarea')
    await raw.setValue('{"new":')
    expect(raw.attributes('aria-invalid')).toBe('true')
    expect(raw.element.value).toBe('{"new":')
    expect(wrapper.get('[role="alert"]').text()).toContain(zh.admin.channelMonitor.advanced.bodyJsonError)
    await raw.setValue('{"new":{"input":"-1"}}')
    expect(wrapper.get('[role="alert"]').text()).toContain(zh.admin.groups.videoPricing.modelPriceInvalid)
    await raw.setValue('{"new":{"input":"1e999"}}')
    expect(raw.attributes('aria-invalid')).toBe('true')
    await raw.setValue('{"new":{"input":"0","intervals":[{"min_tokens":0,"max_tokens":2},{"min_tokens":1}]}}')
    expect(wrapper.get('[role="alert"]').text()).toContain('重叠')
    await raw.setValue('{"new":{"input":"0","intervals":[{"min_tokens":0,"max_tokens":2},{"min_tokens":2}]}}')
    expect(raw.attributes('aria-invalid')).toBe('false')
    await switchMode(false)
    expect(wrapper.get<HTMLInputElement>('input[name="input"]').element.value).toBe('0')
    expect(wrapper.findAll('[data-testid="pricing-interval"]')).toHaveLength(2)
  })

  it.each(['9007199254740993', '0.1234567890123456789012345', '1e-999'])('keeps the inexact unquoted number %s in Raw without rounding it', async number => {
    const initial = `{"model":{"extra":${number}, "input":"${number}"}}`
    const { wrapper, value } = mountEditor(initial)
    expect(wrapper.get('textarea').element.value).toBe(initial)
    expect(wrapper.get('[role="alert"]').text()).toContain(number)
    expect(wrapper.find(firstModel).exists()).toBe(false)
    const fixed = '{"model":{"extra":0.125, "input":"0.1234567890123456789012345"}}'
    await wrapper.get('textarea').setValue(fixed)
    expect(value.value).toBe(fixed)
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })

  it('opens legal non-structural legacy data in Raw and retains the original text', async () => {
    const initial = '{ "old": null, "other": {"Input":"0", "intervals":[null]} }'
    const { wrapper, value, switchMode } = mountEditor(initial)
    expect(wrapper.get('textarea').element.value).toBe(initial)
    expect(wrapper.get('[role="status"]').text()).toContain(en.common.notAvailable)
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    await wrapper.get('textarea').setValue('{"old":{}}')
    await switchMode(false)
    expect(wrapper.get<HTMLInputElement>('[data-testid="model-name"]').element.value).toBe('old')
    expect(value.value).toBe('{"old":{}}')
  })

  it('renders independent responsive grids for base prices, multipliers and interval controls', () => {
    const { wrapper } = mountEditor(JSON.stringify(legacy))
    const grid = 'grid-cols-[repeat(auto-fit,minmax(min(100%,8rem),1fr))]'
    expect(wrapper.get('input[name="input"]').element.closest('fieldset')?.classList).toContain(grid)
    expect(wrapper.get('input[name="effort-low"]').element.closest('fieldset')?.classList).toContain(grid)
    expect(wrapper.get('input[name="max_tokens"]').element.parentElement?.parentElement?.classList).toContain(grid)
    expect(wrapper.findComponent({ name: 'PricingEntryCard' }).exists()).toBe(false)
    expect(wrapper.findComponent({ name: 'IntervalRow' }).exists()).toBe(false)
  })
})

const group = {
  id: 12, name: 'Team group', description: null, platform: 'anthropic', status: 'active',
  rate_multiplier: 1, subscription_type: 'standard', model_pricing: legacy,
  sort_order: 0, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z',
}
const paged = (row: object) => ({ items: [row], total: 1, pages: 1 })

async function mountGroups() {
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [createPinia(), localePlugin()],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /></div>' },
        DataTable: {
          props: ['data'],
          template: '<div><div v-for="row in data" :key="row.id" data-testid="group-row"><slot name="cell-actions" :row="row" /></div></div>',
        },
        BaseDialog: {
          props: ['show', 'width'],
          emits: ['close'],
          template: `<div v-if="show" :data-dialog-width="width">
            <button data-testid="close-dialog" @click="$emit('close')" /><slot /><slot name="footer" />
          </div>`,
        },
        Select: true, Icon: true, GroupRateMultipliersModal: true, GroupRPMOverridesModal: true,
      },
    },
  })
  await flushPromises()
  const create = async () => { await wrapper.get('[data-tour="groups-create-btn"]').trigger('click') }
  const edit = async () => {
    const button = wrapper.get('[data-testid="group-row"]').findAll('button').find(item => item.text() === en.common.edit)
    expect(button).toBeDefined()
    await button!.trigger('click')
    await flushPromises()
  }
  return { wrapper, create, edit }
}

describe('GroupsView group pricing integration', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    Object.assign(auth, { isSimpleMode: false, runModePending: false })
    api.list.mockResolvedValue(paged(group))
    api.create.mockResolvedValue(group)
    api.update.mockResolvedValue(group)
    api.getAll.mockResolvedValue([])
    api.getUsageSummary.mockResolvedValue([])
    api.getCapacitySummary.mockResolvedValue([])
    api.getModelsListCandidates.mockResolvedValue([])
  })

  it('creates and edits in wide dialogs, with the real editor and an undamaged update payload', async () => {
    const { wrapper, create, edit } = await mountGroups()
    await create()
    const createForm = wrapper.get('[data-dialog-width="wide"] #create-group-form')
    expect(createForm.findComponent(GroupModelPricingEditor).exists()).toBe(true)
    await createForm.get('[data-testid="new-model"]').setValue('discard-me')
    await createForm.get('[data-testid="add-model"]').trigger('click')
    await wrapper.get('[data-testid="close-dialog"]').trigger('click')
    await create()
    expect(wrapper.getComponent(GroupModelPricingEditor).props('modelValue')).toBe('{}')
    await wrapper.get('[data-testid="close-dialog"]').trigger('click')

    await edit()
    const form = wrapper.get('[data-dialog-width="wide"] #edit-group-form')
    expect(form.findComponent(GroupModelPricingEditor).exists()).toBe(true)
    await form.get(`${firstModel} input[name="output"]`).setValue('0.00001000')
    await form.trigger('submit')
    await flushPromises()
    // Assert the API payload, not database round-trip: the current typed Go DTO drops unknown
    // fields, and the Axios JSON parser has already converted response numbers to JS Numbers.
    expect(api.update).toHaveBeenCalledWith(12, expect.objectContaining({
      model_pricing: { ...legacy, 'gpt-long-model': { ...legacy['gpt-long-model'], output: '0.00001000' } },
    }))
  })

  it('blocks invalid pricing before the API and submits an empty map when Raw is cleared', async () => {
    const { wrapper, edit } = await mountGroups()
    await edit()
    const form = wrapper.get('#edit-group-form')
    const editor = wrapper.getComponent(GroupModelPricingEditor)
    await editor.findAll('button').find(button => button.text() === toggle(true))!.trigger('click')
    await editor.get('textarea').setValue('{"x":{"intervals":[{"min_tokens":-1}]}}')
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      await form.trigger('submit')
      await flushPromises()
      expect(api.update).not.toHaveBeenCalled()
      expect(api.showError).toHaveBeenCalled()
      expect(editor.get('textarea').element.value).toContain('"min_tokens":-1')
    } finally {
      consoleError.mockRestore()
    }
    await editor.get('textarea').setValue('')
    await form.trigger('submit')
    await flushPromises()
    expect(api.update).toHaveBeenCalledWith(12, expect.objectContaining({ model_pricing: {} }))
  })

  it('can save other fields with legal Raw-only legacy pricing and uses {} for stored null', async () => {
    const rawOnly = { nullable: null, alias: { Input: '0' } }
    api.list.mockResolvedValue(paged({ ...group, model_pricing: rawOnly }))
    const { wrapper, edit } = await mountGroups()
    await edit()
    expect(wrapper.getComponent(GroupModelPricingEditor).find('[role="status"]').exists()).toBe(true)
    api.list.mockResolvedValue(paged({ ...group, model_pricing: null }))
    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()
    expect(api.update).toHaveBeenCalledWith(12, expect.objectContaining({ model_pricing: rawOnly }))
    await edit()
    expect(wrapper.getComponent(GroupModelPricingEditor).props('modelValue')).toBe('{}')
  })

  it('keeps create and edit narrow without exposing the editor in simple mode, and closes on pending', async () => {
    auth.isSimpleMode = true
    const { wrapper, create, edit } = await mountGroups()
    await create()
    expect(wrapper.find('[data-dialog-width="normal"] #create-group-form').exists()).toBe(true)
    expect(wrapper.findComponent(GroupModelPricingEditor).exists()).toBe(false)
    await wrapper.get('[data-testid="close-dialog"]').trigger('click')
    await edit()
    expect(wrapper.find('[data-dialog-width="normal"] #edit-group-form').exists()).toBe(true)
    expect(wrapper.findComponent(GroupModelPricingEditor).exists()).toBe(false)
    auth.runModePending = true
    await flushPromises()
    expect(wrapper.find('[data-dialog-width]').exists()).toBe(false)
    expect(wrapper.findComponent(GroupModelPricingEditor).exists()).toBe(false)
  })
})
