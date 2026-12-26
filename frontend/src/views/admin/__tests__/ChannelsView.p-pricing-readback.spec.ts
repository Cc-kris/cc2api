import { afterEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false, media: query, onchange: null,
    addEventListener: () => {}, removeEventListener: () => {},
    addListener: () => {}, removeListener: () => {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia
})

import { enableAutoUnmount, flushPromises, mount, type DOMWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { Channel } from '@/api/admin/channels'
import {
  BUILTIN_PLATFORM_CATALOG,
  resetPlatformCatalog,
  setPlatformCatalog,
  type PlatformSpec,
} from '@/constants/platformCatalog'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ChannelsView from '../ChannelsView.vue'

const { provider, editGroupId, createGroupId, model, existingChannel } = vi.hoisted(() => {
  const provider: PlatformSpec = {
    id: 'ac09_pricing_fixture', display_name: 'Pricing Fixture', gateway: 'openai',
    group_platform: true, quota_platform: true, cn_provider: false,
  }
  const editGroupId = 81
  const createGroupId = 82
  const model = 'fixture-priced-model'
  const existingChannel = {
    id: 5,
    name: 'Existing fixture',
    description: '',
    status: 'active',
    billing_model_source: 'channel_mapped',
    restrict_models: false,
    group_ids: [editGroupId],
    model_mapping: {},
    features_config: {},
    apply_pricing_to_account_stats: false,
    account_stats_pricing_rules: [],
    model_pricing: [{
      platform: provider.id,
      models: [model],
      billing_mode: 'token',
      input_price: 0.000003,
      output_price: 0.000015,
      cache_write_price: null,
      cache_read_price: 0.0000003,
      image_output_price: null,
      per_request_price: null,
      intervals: [],
    }],
    created_at: '2026-11-01T00:00:00Z',
    updated_at: '2026-11-01T00:00:00Z',
  } satisfies Channel
  return { provider, editGroupId, createGroupId, model, existingChannel }
})

// Offline stub for PricingEntryCard's default-price lookup (the blocked XHR).
vi.mock('@/api/admin/channels', () => ({
  default: { getModelDefaultPricing: vi.fn().mockResolvedValue({ found: false }) },
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channels: {
      list: vi.fn(),
      syncPricingModels: vi.fn().mockResolvedValue({ models: [model] }),
      create: vi.fn().mockResolvedValue({ id: 1 }),
      update: vi.fn().mockResolvedValue({ id: 5 }),
    },
    groups: { getAll: vi.fn() },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }) },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))

enableAutoUnmount(afterEach)
afterEach(() => {
  resetPlatformCatalog()
  vi.clearAllMocks()
})

// Literal labels from src/i18n/locales/{en,zh}.ts (admin.channels.form).
const LABELS = {
  en: { input: 'Input', output: 'Output', cacheRead: 'Cache Read', modelsPlaceholder: 'Type full model name and press Enter' },
  zh: { input: '输入', output: '输出', cacheRead: '缓存读取', modelsPlaceholder: '输入完整模型名后按回车添加' },
} as const

function mountView(locale: 'en' | 'zh') {
  const i18n = createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false })
  const wrapper = mount(ChannelsView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /></div>' },
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        ConfirmDialog: true,
      },
    },
  })
  return { wrapper, t: i18n.global.t as (key: string) => string }
}

it.each([true, { anthropic: true }])('reads and persists Bedrock compatibility from %j (V09-AC119)', async initial => {
  const channel = { ...existingChannel, model_pricing: [], features_config: { bedrock_cc_compat: initial } }
  vi.mocked(adminAPI.groups.getAll).mockResolvedValue([
    { id: editGroupId, platform: 'anthropic', name: 'Anthropic group', rate_multiplier: 1 },
  ] as never)
  vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)
  const { wrapper, t } = mountView('en')
  await flushPromises()

  async function openEdit() {
    await wrapper.findAll('button').find(button => button.classes().includes('p-1.5'))!.trigger('click')
    await flushPromises()
    return wrapper.get('#channel-form')
  }

  function bedrockToggle(form: DOMWrapper<Element>) {
    const label = form.findAll('label').find(item => item.text() === t('admin.channels.form.bedrockCCCompat'))!
    const toggle = form.findAll('button[role="switch"]').find(button =>
      button.element.parentElement?.contains(label.element))
    expect(toggle).toBeDefined()
    return toggle!
  }

  const form = await openEdit()
  const toggle = bedrockToggle(form)
  expect(toggle.attributes('aria-checked')).toBe('true')
  await toggle.trigger('click')
  vi.mocked(adminAPI.channels.list).mockResolvedValue({
    items: [{ ...channel, features_config: { bedrock_cc_compat: { anthropic: false } } }], total: 1,
  } as never)
  await form.trigger('submit')
  await flushPromises()
  expect(adminAPI.channels.update).toHaveBeenCalledWith(channel.id, expect.objectContaining({
    features_config: expect.objectContaining({ bedrock_cc_compat: { anthropic: false } }),
  }))
  expect(bedrockToggle(await openEdit()).attributes('aria-checked')).toBe('false')
})

// Finds the single-input wrapper whose only label is the literal price label.
function priceInput(form: DOMWrapper<Element>, label: string) {
  const wraps = form.findAll('div').filter(d => {
    const labels = d.findAll('label')
    return labels.length === 1 && labels[0].text() === label && d.findAll('input').length === 1
  })
  if (wraps.length !== 1) throw new Error(`expected one price input for "${label}", found ${wraps.length}`)
  return wraps[0].find('input')
}

describe.each(['en', 'zh'] as const)('P channel pricing create/edit readback (%s)', locale => {
  const labels = LABELS[locale]

  it('creates nonempty pricing for the new platform on the new group ID', async () => {
    setPlatformCatalog({ platforms: [...BUILTIN_PLATFORM_CATALOG.platforms, provider] })
    const createGroup = { id: createGroupId, platform: provider.id, name: 'Pricing create group', rate_multiplier: 1 }
    vi.mocked(adminAPI.groups.getAll).mockResolvedValue([
      { id: editGroupId, platform: provider.id, name: 'Pricing fixture group', rate_multiplier: 1 },
      createGroup,
    ] as never)
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [existingChannel], total: 1 } as never)
    const { wrapper, t } = mountView(locale)
    await flushPromises()

    await wrapper.findAll('button').find(b => b.text() === t('admin.channels.createChannel'))!.trigger('click')
    await flushPromises()
    const form = wrapper.get('#channel-form')
    await form.findAll('input[type="text"]')
      .find(i => i.attributes('placeholder') === t('admin.channels.form.namePlaceholder'))!
      .setValue('P pricing fixture')
    await form.findAll('label').find(l => l.text() === provider.display_name)!.get('input[type="checkbox"]').setValue(true)
    await wrapper.findAll('button.channel-tab').find(b => b.text() === provider.display_name)!.trigger('click')
    await form.findAll('label').find(l => l.text().includes(createGroup.name))!.get('input[type="checkbox"]').setValue(true)
    // Model Mapping also renders a "+ Add"; the Model Pricing button comes last in the section.
    await form.findAll('button').filter(b => b.text() === `+ ${t('common.add')}`).at(-1)!.trigger('click')
    await flushPromises()
    const modelInput = form.findAll('input[type="text"]')
      .find(i => i.attributes('placeholder') === labels.modelsPlaceholder)!
    await modelInput.setValue(model)
    await modelInput.trigger('keydown', { key: 'Enter' })
    await flushPromises()

    await priceInput(form, labels.input).setValue('3')
    await priceInput(form, labels.output).setValue('15')
    await priceInput(form, labels.cacheRead).setValue('0.3')
    await form.trigger('submit')
    await flushPromises()

    expect(adminAPI.channels.create).toHaveBeenCalledTimes(1)
    const createReq = vi.mocked(adminAPI.channels.create).mock.calls[0][0]
    expect(createReq.group_ids).toEqual([createGroupId])
    expect(createReq.model_pricing).toEqual([expect.objectContaining({
      platform: provider.id,
      models: [model],
      billing_mode: 'token',
      input_price: 0.000003,
      output_price: 0.000015,
      cache_read_price: 0.0000003,
    })])
  })

  it('reads back saved pricing on edit and submits the update on the existing group ID', async () => {
    setPlatformCatalog({ platforms: [...BUILTIN_PLATFORM_CATALOG.platforms, provider] })
    vi.mocked(adminAPI.groups.getAll).mockResolvedValue([
      { id: editGroupId, platform: provider.id, name: 'Pricing fixture group', rate_multiplier: 1 },
    ] as never)
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [existingChannel], total: 1 } as never)
    const { wrapper } = mountView(locale)
    await flushPromises()

    expect(wrapper.text()).toContain('Existing fixture')
    await wrapper.findAll('button').find(b => b.classes().includes('p-1.5'))!.trigger('click')
    await flushPromises()
    const form = wrapper.get('#channel-form')
    expect((priceInput(form, labels.input).element as HTMLInputElement).value).toBe('3')
    expect((priceInput(form, labels.output).element as HTMLInputElement).value).toBe('15')
    expect((priceInput(form, labels.cacheRead).element as HTMLInputElement).value).toBe('0.3')

    await priceInput(form, labels.output).setValue('20')
    await form.trigger('submit')
    await flushPromises()

    expect(adminAPI.channels.update).toHaveBeenCalledTimes(1)
    const [id, updateReq] = vi.mocked(adminAPI.channels.update).mock.calls[0]
    expect(id).toBe(existingChannel.id)
    expect(updateReq.group_ids).toEqual([editGroupId])
    expect(updateReq.model_pricing).toEqual([expect.objectContaining({
      platform: provider.id,
      models: [model],
      input_price: 0.000003,
      output_price: 0.00002,
      cache_read_price: 0.0000003,
    })])
  })
})
