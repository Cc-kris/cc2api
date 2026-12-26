import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import {
  BUILTIN_PLATFORM_CATALOG,
  getPlatformSpec,
  resetPlatformCatalog,
  setPlatformCatalog,
  supportsPricingModelSync,
  type PlatformSpec,
} from '@/constants/platformCatalog'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ChannelsView from '../ChannelsView.vue'

const { provider, channelGroup, model } = vi.hoisted(() => {
  const provider: PlatformSpec = {
    id: 'ac09_channel_fixture', display_name: 'Catalog Channel Fixture', gateway: 'openai',
    group_platform: true, quota_platform: true, cn_provider: false, litellm_provider: 'fixture-catalog',
  }
  return {
    provider,
    channelGroup: { id: 71, platform: provider.id, name: 'Fixture channel group', rate_multiplier: 1 },
    model: 'fixture-catalog-model',
  }
})

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channels: {
      list: vi.fn().mockResolvedValue({ items: [], total: 0 }),
      syncPricingModels: vi.fn().mockResolvedValue({ models: [model] }),
      create: vi.fn().mockResolvedValue({ id: 1 }),
    },
    groups: {
      getAll: vi.fn().mockResolvedValue([
        channelGroup,
        { id: 72, platform: 'openai', name: 'Other platform group', rate_multiplier: 1 },
      ]),
    },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }) },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))

enableAutoUnmount(afterEach)
afterEach(() => {
  resetPlatformCatalog()
  vi.clearAllMocks()
})

describe.each(['en', 'zh'] as const)('AC09 channel catalog (%s)', locale => {
  it('enables a new platform with a neutral label, syncs models and submits pricing under its ID', async () => {
    setPlatformCatalog({ platforms: [...BUILTIN_PLATFORM_CATALOG.platforms, provider] })
    const i18n = createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false })
    const { t, te } = i18n.global
    const wrapper = mount(ChannelsView, {
      global: {
        plugins: [i18n],
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: { template: '<div><slot name="filters" /></div>' },
          BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
          ConfirmDialog: true,
        },
      },
    })
    expect(te(`admin.groups.platforms.${provider.id}`)).toBe(false)
    await wrapper.findAll('button').find(button => button.text() === t('admin.channels.createChannel'))!.trigger('click')
    await flushPromises()

    const form = wrapper.get('#channel-form')
    const nameInput = form.findAll('input[type="text"]').find(input =>
      input.attributes('placeholder') === t('admin.channels.form.namePlaceholder'))!
    await nameInput.setValue('AC09 fixture')
    const platformChips = () => form.findAll('label').filter(label =>
      label.find('svg').exists() && label.find('input[type="checkbox"]').exists())
    expect(platformChips().map(label => label.text())).not.toContain(t('admin.groups.platforms.ollama', 'Ollama'))
    const chip = platformChips().find(label => label.text() === provider.display_name)!
    expect(chip.get('span').classes()).toContain('text-neutral-600')
    await chip.get('input[type="checkbox"]').setValue(true)

    const tab = wrapper.findAll('button.channel-tab').find(button => button.text() === provider.display_name)!
    expect(tab.get('span').classes()).toContain('text-neutral-600')
    await tab.trigger('click')
    const group = form.findAll('label').find(label => label.text().includes(channelGroup.name))!
    expect(form.text()).not.toContain('Other platform group')
    await group.get('input[type="checkbox"]').setValue(true)
    await form.findAll('button').find(button => button.text() === t('admin.channels.form.syncLatestModels'))!.trigger('click')
    await flushPromises()
    expect(adminAPI.channels.syncPricingModels).toHaveBeenCalledTimes(1)
    expect(adminAPI.channels.syncPricingModels).toHaveBeenCalledWith(provider.id)

    await form.trigger('submit')
    await flushPromises()
    expect(adminAPI.channels.create).toHaveBeenCalledTimes(1)
    expect(adminAPI.channels.create).toHaveBeenCalledWith(expect.objectContaining({
      name: 'AC09 fixture',
      group_ids: [channelGroup.id],
      model_pricing: [expect.objectContaining({ platform: provider.id, models: [model], billing_mode: 'token' })],
    }))
  })
})

describe('V09-AC188 CN providers and Gemini channel pricing catalog', () => {
  it('maps kimi/zhipu/deepseek/gemini to their catalog providers and enables pricing sync', () => {
    const expected: Record<string, string> = {
      kimi: 'moonshot',
      zhipu: 'zhipu',
      deepseek: 'deepseek',
      gemini: 'gemini',
    }
    for (const [platform, providerId] of Object.entries(expected)) {
      const spec = getPlatformSpec(platform)
      expect(spec?.group_platform).toBe(true)
      expect(spec?.litellm_provider).toBe(providerId)
      expect(supportsPricingModelSync(platform)).toBe(true)
    }
  })

  it('syncs and saves kimi pricing without exposing composite groups or upstream_cost_multiplier', async () => {
    vi.mocked(adminAPI.groups.getAll).mockResolvedValue([
      { id: 81, platform: 'kimi', name: 'Kimi local group', rate_multiplier: 1 } as any,
      { id: 82, platform: 'composite', name: 'Composite root group', rate_multiplier: 1 } as any,
    ])
    vi.mocked(adminAPI.channels.syncPricingModels).mockResolvedValueOnce({ models: ['kimi-k2-0905-preview'] } as any)
    const i18n = createI18n({ legacy: false, locale: 'zh', messages: { en, zh }, missingWarn: false })
    const { t } = i18n.global
    try {
      const wrapper = mount(ChannelsView, {
        global: {
          plugins: [i18n],
          stubs: {
            AppLayout: { template: '<div><slot /></div>' },
            TablePageLayout: { template: '<div><slot name="filters" /></div>' },
            BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
            ConfirmDialog: true,
          },
        },
      })

      await wrapper.findAll('button').find(button => button.text() === t('admin.channels.createChannel'))!.trigger('click')
      await flushPromises()

      const form = wrapper.get('#channel-form')
      const nameInput = form.findAll('input[type="text"]').find(input =>
        input.attributes('placeholder') === t('admin.channels.form.namePlaceholder'))!
      await nameInput.setValue('AC188 kimi channel')

      const kimiLabel = getPlatformSpec('kimi')!.display_name
      const kimiChip = form.findAll('label').find(label =>
        label.text() === kimiLabel && label.find('input[type="checkbox"]').exists())!
      await kimiChip.get('input[type="checkbox"]').setValue(true)

      const tab = wrapper.findAll('button.channel-tab').find(button => button.text() === kimiLabel)!
      await tab.trigger('click')
      expect(form.text()).toContain('Kimi local group')
      expect(form.text()).not.toContain('Composite root group')

      const groupLabel = form.findAll('label').find(label => label.text().includes('Kimi local group'))!
      await groupLabel.get('input[type="checkbox"]').setValue(true)
      await form.findAll('button').find(button => button.text() === t('admin.channels.form.syncLatestModels'))!.trigger('click')
      await flushPromises()
      expect(adminAPI.channels.syncPricingModels).toHaveBeenCalledWith('kimi')

      await form.trigger('submit')
      await flushPromises()
      expect(adminAPI.channels.create).toHaveBeenCalledTimes(1)
      const payload = vi.mocked(adminAPI.channels.create).mock.calls[0][0] as unknown as Record<string, unknown>
      expect(payload).not.toHaveProperty('upstream_cost_multiplier')
      expect(payload).toMatchObject({
        name: 'AC188 kimi channel',
        group_ids: [81],
        model_pricing: [expect.objectContaining({ platform: 'kimi', models: ['kimi-k2-0905-preview'], billing_mode: 'token' })],
      })
    } finally {
      vi.mocked(adminAPI.groups.getAll).mockResolvedValue([
        channelGroup,
        { id: 72, platform: 'openai', name: 'Other platform group', rate_multiplier: 1 },
      ] as any)
    }
  })
})
