import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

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
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ChannelsView from '../ChannelsView.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: {
    channels: {
      list: vi.fn(),
      create: vi.fn().mockResolvedValue({ id: 99 }),
      update: vi.fn().mockResolvedValue({ id: 1 }),
    },
    groups: { getAll: vi.fn() },
    settings: { getWebSearchEmulationConfig: vi.fn() },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))

const GROUPS = [
  { id: 1, platform: 'anthropic', name: 'Anthropic Main', rate_multiplier: 1 },
  { id: 2, platform: 'openai', name: 'OpenAI Main', rate_multiplier: 1 },
  { id: 3, platform: 'zhipu', name: 'Zhipu Main', rate_multiplier: 1 },
  { id: 4, platform: 'gemini', name: 'Gemini Main', rate_multiplier: 1 },
  { id: 5, platform: 'deepseek', name: 'DeepSeek Main', rate_multiplier: 1 },
  { id: 6, platform: 'grok', name: 'Grok Main', rate_multiplier: 1 },
  { id: 7, platform: 'openai', name: 'OpenAI Free', rate_multiplier: 1 },
] as const

function makeChannel(overrides: Partial<Channel> = {}): Channel {
  return {
    id: 1,
    name: 'Test Channel',
    description: '',
    status: 'active',
    billing_model_source: 'channel_mapped',
    restrict_models: false,
    group_ids: [1],
    model_pricing: [],
    model_mapping: {},
    features_config: {},
    apply_pricing_to_account_stats: false,
    account_stats_pricing_rules: [],
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
    ...overrides,
  }
}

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
  return { wrapper, t: i18n.global.t as (key: string, params?: Record<string, unknown>) => string }
}

function activeTabPanel(form: DOMWrapper<Element>): DOMWrapper<Element> {
  const panel = form.findAll('div.space-y-4').find(el =>
    el.element.parentElement === form.element && (el.element as HTMLElement).style.display !== 'none'
  )
  expect(panel).toBeDefined()
  return panel!
}

function findActiveTabToggle(form: DOMWrapper<Element>, labelText: string): DOMWrapper<Element> | undefined {
  const panel = activeTabPanel(form)
  const label = panel.findAll('label').find(item => item.text() === labelText)
  if (!label) return undefined
  return panel.findAll('button[role="switch"]').find(button =>
    button.element.parentElement?.contains(label.element)
  )
}

function findWebSearchToggle(form: DOMWrapper<Element>, labelText: string): DOMWrapper<Element> | undefined {
  return findActiveTabToggle(form, labelText)
}

async function openEdit(wrapper: ReturnType<typeof mountView>['wrapper']) {
  await wrapper.findAll('button').find(button => button.classes().includes('p-1.5'))!.trigger('click')
  await flushPromises()
  return wrapper.get('#channel-form')
}

async function switchTab(wrapper: ReturnType<typeof mountView>['wrapper'], tabLabel: string) {
  const tab = wrapper.findAll('button.channel-tab').find(button => button.text().includes(tabLabel))
  expect(tab).toBeDefined()
  await tab!.trigger('click')
  await flushPromises()
}

enableAutoUnmount(afterEach)

beforeEach(() => {
  vi.clearAllMocks()
  vi.mocked(adminAPI.groups.getAll).mockResolvedValue([...GROUPS] as never)
})

describe('ChannelsView web_search_emulation per-platform preservation (V09-T59)', () => {
  describe.each(['en', 'zh'] as const)('locale %s', locale => {
    it('shows toggles with localized platform hint for anthropic and openai only', async () => {
      vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
        enabled: true,
        providers: [{ type: 'tavily', api_key: 'k' }],
      } as never)
      const channel = makeChannel({
        group_ids: [1, 2, 3, 4, 5, 6],
        features_config: {
          web_search_emulation: { anthropic: true, openai: false, zhipu: true },
        },
      })
      vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

      const { wrapper, t } = mountView(locale)
      await flushPromises()
      const form = await openEdit(wrapper)
      const labelText = t('admin.channels.form.webSearchEmulation')
      expect(labelText).not.toBe('admin.channels.form.webSearchEmulation')

      // Supported: anthropic (true)
      await switchTab(wrapper, t('admin.groups.platforms.anthropic'))
      const anthropicToggle = findWebSearchToggle(form, labelText)
      expect(anthropicToggle?.attributes('aria-checked')).toBe('true')
      const anthropicHint = t('admin.channels.form.webSearchEmulationHint', {
        platform: t('admin.groups.platforms.anthropic'),
      })
      expect(anthropicHint).not.toBe('admin.channels.form.webSearchEmulationHint')
      expect(activeTabPanel(form).text()).toContain(anthropicHint)
      if (locale === 'en') expect(anthropicHint).not.toMatch(/[\u4e00-\u9fff]/)

      // Supported: openai (false) — hint names OpenAI, not hardcoded Anthropic
      await switchTab(wrapper, t('admin.groups.platforms.openai'))
      const openaiToggle = findWebSearchToggle(form, labelText)
      expect(openaiToggle?.attributes('aria-checked')).toBe('false')
      const openaiHint = t('admin.channels.form.webSearchEmulationHint', {
        platform: t('admin.groups.platforms.openai'),
      })
      expect(openaiHint).toContain('OpenAI')
      expect(openaiHint).not.toContain('Anthropic')
      expect(activeTabPanel(form).text()).toContain(openaiHint)
      if (locale === 'en') expect(openaiHint).not.toMatch(/[\u4e00-\u9fff]/)

      // Unsupported platforms must never display a Web Search toggle
      for (const unsupported of ['zhipu', 'gemini', 'deepseek', 'grok'] as const) {
        await switchTab(wrapper, t(`admin.groups.platforms.${unsupported}`))
        expect(findWebSearchToggle(form, labelText)).toBeUndefined()
      }

      // Toggle openai on and submit; unsupported keys (including zhipu) must not be sent
      await switchTab(wrapper, t('admin.groups.platforms.openai'))
      await openaiToggle!.trigger('click')
      await form.trigger('submit')
      await flushPromises()

      expect(adminAPI.channels.update).toHaveBeenCalledTimes(1)
      const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
      expect(req.features_config).not.toBeNull()
      expect(req.features_config?.web_search_emulation).toEqual({
        anthropic: true,
        openai: true,
      })
      for (const unsupported of ['zhipu', 'gemini', 'deepseek', 'grok']) {
        expect(req.features_config?.web_search_emulation).not.toHaveProperty(unsupported)
      }
    })
  })

  it('submits only the edited supported platform so unshown platforms are preserved by backend merge', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: true,
      providers: [{ type: 'tavily', api_key: 'k' }],
    } as never)
    const channel = makeChannel({
      group_ids: [1], // only anthropic section active in form
      features_config: {
        web_search_emulation: { anthropic: true, openai: true },
        bedrock_cc_compat: { anthropic: true },
      },
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper, t } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)
    await switchTab(wrapper, 'Anthropic')
    const toggle = findWebSearchToggle(form, t('admin.channels.form.webSearchEmulation'))!
    expect(toggle.attributes('aria-checked')).toBe('true')
    await toggle.trigger('click')
    await form.trigger('submit')
    await flushPromises()

    const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
    expect(req.features_config).toEqual({
      web_search_emulation: { anthropic: false },
      bedrock_cc_compat: { anthropic: true },
    })
    expect(req.features_config?.web_search_emulation).not.toHaveProperty('openai')
  })

  it('omits web_search_emulation when global switch is disabled while preserving bedrock_cc_compat and custom keys', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: false,
      providers: [],
    } as never)
    const channel = makeChannel({
      group_ids: [1, 2],
      features_config: {
        web_search_emulation: { anthropic: true, openai: true },
        bedrock_cc_compat: { anthropic: true },
        custom_flag: 'keep-me',
      },
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper, t } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)

    await switchTab(wrapper, 'Anthropic')
    expect(findWebSearchToggle(form, t('admin.channels.form.webSearchEmulation'))).toBeUndefined()
    await switchTab(wrapper, 'OpenAI')
    expect(findWebSearchToggle(form, t('admin.channels.form.webSearchEmulation'))).toBeUndefined()

    await form.trigger('submit')
    await flushPromises()

    const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
    expect(req.features_config).not.toBeNull()
    expect(req.features_config).not.toHaveProperty('web_search_emulation')
    expect(req.features_config).toMatchObject({
      bedrock_cc_compat: { anthropic: true },
      custom_flag: 'keep-me',
    })
  })

  it('omits web_search_emulation when global switch is enabled but providers list is empty', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: true,
      providers: [],
    } as never)
    const channel = makeChannel({
      group_ids: [2],
      features_config: { web_search_emulation: { openai: true } },
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)
    await form.trigger('submit')
    await flushPromises()

    const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
    expect(req.features_config).not.toHaveProperty('web_search_emulation')
  })

  it('omits web_search_emulation when channel only contains unsupported platforms', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: true,
      providers: [{ type: 'tavily', api_key: 'k' }],
    } as never)
    const channel = makeChannel({
      group_ids: [3, 4], // zhipu & gemini only
      features_config: {
        web_search_emulation: { zhipu: true },
        custom_flag: 'preserved',
      },
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper, t } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)
    await switchTab(wrapper, 'Zhipu')
    expect(findWebSearchToggle(form, t('admin.channels.form.webSearchEmulation'))).toBeUndefined()
    await switchTab(wrapper, 'Gemini')
    expect(findWebSearchToggle(form, t('admin.channels.form.webSearchEmulation'))).toBeUndefined()

    await form.trigger('submit')
    await flushPromises()

    const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
    expect(req.features_config).toEqual({ custom_flag: 'preserved' })
    expect(req.features_config).not.toHaveProperty('web_search_emulation')
  })

  it('handles missing features_config.web_search_emulation on edit and create', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: true,
      providers: [{ type: 'tavily', api_key: 'k' }],
    } as never)
    const channel = makeChannel({
      group_ids: [2],
      features_config: undefined,
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper, t } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)
    await switchTab(wrapper, 'OpenAI')
    const toggle = findWebSearchToggle(form, t('admin.channels.form.webSearchEmulation'))!
    expect(toggle.attributes('aria-checked')).toBe('false')
    await form.trigger('submit')
    await flushPromises()

    expect(adminAPI.channels.update).toHaveBeenCalledWith(1, expect.objectContaining({
      features_config: expect.objectContaining({
        web_search_emulation: { openai: false },
      }),
    }))

    // Create channel with openai enabled and toggle on
    await wrapper.findAll('button').find(b => b.text() === t('admin.channels.createChannel'))!.trigger('click')
    await flushPromises()
    const createForm = wrapper.get('#channel-form')
    await createForm.findAll('input[type="text"]')
      .find(i => i.attributes('placeholder') === t('admin.channels.form.namePlaceholder'))!
      .setValue('OpenAI Search Channel')
    await createForm.findAll('label').find(l => l.text() === 'OpenAI')!.get('input[type="checkbox"]').setValue(true)
    await switchTab(wrapper, 'OpenAI')
    await createForm.findAll('label').find(l => l.text().includes('OpenAI Free'))!.get('input[type="checkbox"]').setValue(true)
    await findWebSearchToggle(createForm, t('admin.channels.form.webSearchEmulation'))!.trigger('click')
    await createForm.trigger('submit')
    await flushPromises()

    expect(adminAPI.channels.create).toHaveBeenCalledWith(expect.objectContaining({
      features_config: expect.objectContaining({
        web_search_emulation: { openai: true },
      }),
    }))
  })

  it('preserves bedrock_cc_compat and codex_image_generation_bridge when their platform sections are absent', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: true,
      providers: [{ type: 'tavily', api_key: 'k' }],
    } as never)
    const channel = makeChannel({
      group_ids: [3, 4], // zhipu & gemini only; neither anthropic nor openai section exists
      features_config: {
        web_search_emulation: { zhipu: true },
        bedrock_cc_compat: { anthropic: true },
        codex_image_generation_bridge: { openai: true, orchestrator_group_id: 7 },
        custom_flag: 'preserved',
      },
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)
    await form.trigger('submit')
    await flushPromises()

    const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
    expect(req.features_config).toEqual({
      bedrock_cc_compat: { anthropic: true },
      codex_image_generation_bridge: { openai: true, orchestrator_group_id: 7 },
      custom_flag: 'preserved',
    })
    expect(req.features_config).not.toHaveProperty('web_search_emulation')
  })

  it('updates codex_image_generation_bridge when openai section is present while preserving absent bedrock_cc_compat', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: false,
      providers: [],
    } as never)
    const channel = makeChannel({
      group_ids: [2], // openai only
      features_config: {
        bedrock_cc_compat: { anthropic: true },
        codex_image_generation_bridge: { openai: true, orchestrator_group_id: 7 },
      },
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper, t } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)
    await switchTab(wrapper, 'OpenAI')
    const codexToggle = findActiveTabToggle(form, t('admin.channels.form.codexImageGenerationBridge'))!
    expect(codexToggle.attributes('aria-checked')).toBe('true')
    await codexToggle.trigger('click')
    await form.trigger('submit')
    await flushPromises()

    const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
    expect(req.features_config).toEqual({
      bedrock_cc_compat: { anthropic: true },
      codex_image_generation_bridge: { openai: false },
    })
  })

  it('updates bedrock_cc_compat when anthropic section is present while preserving absent codex_image_generation_bridge', async () => {
    vi.mocked(adminAPI.settings.getWebSearchEmulationConfig).mockResolvedValue({
      enabled: false,
      providers: [],
    } as never)
    const channel = makeChannel({
      group_ids: [1], // anthropic only
      features_config: {
        bedrock_cc_compat: { anthropic: true },
        codex_image_generation_bridge: { openai: true, orchestrator_group_id: 7 },
      },
    })
    vi.mocked(adminAPI.channels.list).mockResolvedValue({ items: [channel], total: 1 } as never)

    const { wrapper, t } = mountView('en')
    await flushPromises()
    const form = await openEdit(wrapper)
    await switchTab(wrapper, 'Anthropic')
    const bedrockToggle = findActiveTabToggle(form, t('admin.channels.form.bedrockCCCompat'))!
    expect(bedrockToggle.attributes('aria-checked')).toBe('true')
    await bedrockToggle.trigger('click')
    await form.trigger('submit')
    await flushPromises()

    const req = vi.mocked(adminAPI.channels.update).mock.calls[0][1]
    expect(req.features_config).toEqual({
      bedrock_cc_compat: { anthropic: false },
      codex_image_generation_bridge: { openai: true, orchestrator_group_id: 7 },
    })
  })
})
