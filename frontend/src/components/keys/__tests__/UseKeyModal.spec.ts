import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

const { copyToClipboard, saveAsMock } = vi.hoisted(() => ({
  copyToClipboard: vi.fn(),
  saveAsMock: vi.fn()
}))
vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard })
}))
vi.mock('file-saver', () => ({
  saveAs: saveAsMock
}))

import UseKeyModal from '../UseKeyModal.vue'

describe('UseKeyModal', () => {
  const key = 'sk-grok-fixture'
  function mountGrok() {
    copyToClipboard.mockReset().mockResolvedValue(true)
    return mount(UseKeyModal, {
      props: { show: true, apiKey: key, baseUrl: 'https://example.com/v1/', platform: 'grok' },
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          Icon: { template: '<span />' }
        }
      }
    })
  }

  it('defaults to Grok CLI with two client tabs and a complete key-free configuration preview', async () => {
    const wrapper = mountGrok()
    expect(wrapper.findAll('nav[aria-label="Client"] button').map(button => button.text())).toEqual([
      'keys.useKeyModal.cliTabs.grokCli', 'keys.useKeyModal.cliTabs.opencode'
    ])
    const blocks = wrapper.findAll('pre code').map(code => code.text())
    const build = blocks.find(content => content.includes('[model."grok-4.5"]'))!
    expect(wrapper.text()).toContain('~/.grok/config.toml')
    for (const value of [
      'models_base_url = "https://example.com/v1"', 'models_list_url = "https://example.com/v1/models"',
      '[auth]\npreferred_method = "api_key"', 'env_key = "XAI_API_KEY"', 'api_backend = "responses"',
      'context_window = 500000', 'web_search = "grok-4.5"', 'supports_backend_search = true',
      '[session]\nauto_compact_threshold_percent = 80', '[features]\nimage_gen = true',
      'image_gen_model_override = "grok-imagine-image-quality"', 'grok-imagine-video', 'grok inspect'
    ]) expect(build).toContain(value)
    expect(blocks[0]).toContain("export XAI_API_KEY='YOUR_SUB2API_API_KEY'")
    expect(wrapper.html()).not.toContain(key)
    expect(copyToClipboard).not.toHaveBeenCalled()

    await wrapper.findAll('button').find(button => button.text() === 'Windows')!.trigger('click')
    expect(wrapper.text()).toContain('%USERPROFILE%\\.grok\\config.toml')
    expect(wrapper.findAll('pre code')[0].text()).toContain("$env:XAI_API_KEY='YOUR_SUB2API_API_KEY'")
    expect(wrapper.html()).not.toContain(key)
    const copyButton = wrapper.findAll('button').find(button => button.text() === 'keys.useKeyModal.copy')!
    await copyButton.trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith(expect.stringContaining(`$env:XAI_API_KEY='${key}'`), 'keys.copied')
    expect(wrapper.text()).toContain('keys.useKeyModal.copied')
    wrapper.unmount()
  })

  it('offers a Codex Responses example without adding a third client tab or embedding the key', () => {
    const wrapper = mountGrok()
    const disclosure = wrapper.get('details')
    expect(disclosure.get('summary').text()).toBe('keys.useKeyModal.grok.codexExample')
    expect(disclosure.text()).toContain('~/.codex/config.toml')
    const config = disclosure.findAll('pre code').find(code => code.text().includes('[model_providers.sub2api_grok]'))!.text()
    for (const value of [
      'model_context_window = 500000', 'base_url = "https://example.com/v1"',
      'env_key = "SUB2API_API_KEY"', '# experimental_bearer_token =',
      'wire_api = "responses"', 'requires_openai_auth = false', 'supports_websockets = false'
    ]) expect(config).toContain(value)
    expect(disclosure.html()).not.toContain(key)
    expect(disclosure.text()).not.toContain('auth.json')
    wrapper.unmount()
  })

  it('renders the OpenCode adapter and four model limits, then reports copy failure and retry success', async () => {
    const wrapper = mountGrok()
    await wrapper.findAll('nav[aria-label="Client"] button')[1].trigger('click')
    expect(wrapper.find('details').exists()).toBe(false)
    const json = JSON.parse(wrapper.get('pre code').text())
    const provider = json.provider.grok
    expect(json.model).toBe('grok/grok-4.5')
    expect(provider.npm).toBe('@ai-sdk/openai-compatible')
    expect(provider.options).toEqual({ baseURL: 'https://example.com/v1', apiKey: 'YOUR_SUB2API_API_KEY' })
    expect(Object.keys(provider.models)).toEqual(['grok-4.5', 'grok-4.3', 'grok-build-0.1', 'grok-composer-2.5-fast'])
    expect(provider.models['grok-4.5'].limit).toEqual({ context: 500000, output: 64000 })
    for (const model of Object.values(provider.models) as { limit: { context: number; output: number } }[]) {
      expect(model.limit.context).toBeGreaterThan(0)
      expect(model.limit.output).toBe(64000)
    }
    expect(copyToClipboard).not.toHaveBeenCalled()
    const copyButton = wrapper.findAll('button').find(button => button.text() === 'keys.useKeyModal.copy')!
    copyToClipboard.mockResolvedValueOnce(false)
    await copyButton.trigger('click')
    expect(wrapper.get('[role="status"]').text()).toBe('common.copyFailed')
    await copyButton.trigger('click')
    const [copied] = copyToClipboard.mock.lastCall!
    expect(JSON.parse(copied).provider.grok.options.apiKey).toBe(key)
    expect(wrapper.get('[role="status"]').text()).toBe('keys.useKeyModal.copied')
    expect(wrapper.html()).not.toContain(key)
    wrapper.unmount()
  })

  it.each([en, zh])('includes Grok paths and inspection guidance in both locales', (locale) => {
    const hints = locale.keys.useKeyModal.grok
    expect(hints.note).toContain('~/.grok/config.toml')
    expect(hints.noteWindows).toContain('%USERPROFILE%\\.grok\\config.toml')
    expect(`${hints.note} ${hints.noteWindows}`).toContain('grok inspect')
    expect(hints.openCodeHint).toContain('opencode.json')
    expect(hints.codexExample).toContain('Codex')
  })

  it('renders Codex config as a single config.toml with inline bearer token', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-test',
        baseUrl: 'https://cc-ai.xyz/v1',
        platform: 'openai'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const codeBlocks = wrapper.findAll('pre code')
    expect(codeBlocks).toHaveLength(1)
    expect(wrapper.text()).toContain('~/.codex/config.toml')
    expect(wrapper.text()).not.toContain('auth.json')

    const configText = codeBlocks[0].text()
    expect(configText).toContain('model_provider = "ccai"')
    expect(configText).toContain('model = "gpt-6.1-sol"')
    expect(configText).toContain('web_search = "live"')
    expect(configText).toContain('experimental_bearer_token = "sk-test"')
    expect(configText).toContain('base_url = "https://cc-ai.xyz"')
    expect(configText).toContain('supports_websockets = true')
    expect(configText).toContain('requires_openai_auth = false')
    expect(configText).toContain('[model_providers.ccai.http_headers]')
    expect(configText).toContain('X-OpenAI-Actor-Authorization = "ccai-image-generation"')
    expect(configText).not.toContain('OPENAI_API_KEY')
  })

  it('renders Codex WebSocket tab with the same single config.toml style', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-ws-test',
        baseUrl: 'https://other.example/v1',
        platform: 'openai'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const codexWsTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.codexCliWs')
    )
    expect(codexWsTab).toBeDefined()
    await codexWsTab!.trigger('click')
    await nextTick()

    const codeBlocks = wrapper.findAll('pre code')
    expect(codeBlocks).toHaveLength(1)
    expect(wrapper.text()).toContain('~/.codex/config.toml')
    expect(wrapper.text()).not.toContain('auth.json')

    const configText = codeBlocks[0].text()
    expect(configText).toContain('model_provider = "ccai"')
    expect(configText).toContain('model = "gpt-6.1-sol"')
    expect(configText).toContain('web_search = "live"')
    expect(configText).toContain('experimental_bearer_token = "sk-ws-test"')
    expect(configText).toContain('base_url = "https://cc-ai.xyz"')
    expect(configText).toContain('supports_websockets = true')
    expect(configText).toContain('[model_providers.ccai.http_headers]')
    expect(configText).toContain('X-OpenAI-Actor-Authorization = "ccai-image-generation"')
    expect(configText).not.toContain('OPENAI_API_KEY')
  })

  it('shows the API key restart notice on Codex tabs only', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-restart',
        baseUrl: 'https://cc-ai.xyz/v1',
        platform: 'openai',
        allowMessagesDispatch: true
      },
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          Icon: { template: '<span />' }
        }
      }
    })

    const notice = wrapper.get('[data-testid="codex-api-key-restart-notice"]')
    expect(notice.text()).toContain('keys.useKeyModal.openai.authModeApiKeyRestartNotice')

    await wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.opencode')
    )!.trigger('click')
    await nextTick()

    expect(wrapper.find('[data-testid="codex-api-key-restart-notice"]').exists()).toBe(false)
  })

  it('keeps OpenAI Claude Code tab on Claude settings instead of Codex config', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-claude-client',
        baseUrl: 'https://cc-ai.xyz/v1',
        platform: 'openai',
        allowMessagesDispatch: true
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const claudeTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.claudeCode')
    )
    expect(claudeTab).toBeDefined()
    await claudeTab!.trigger('click')
    await nextTick()

    const codeBlocks = wrapper.findAll('pre code')
    expect(codeBlocks).toHaveLength(2)
    expect(wrapper.text()).toContain('~/.claude/settings.json')
    expect(wrapper.text()).not.toContain('~/.codex/config.toml')
    expect(wrapper.text()).not.toContain('auth.json')

    const configText = codeBlocks.map((block) => block.text()).join('\n')
    expect(configText).toContain('ANTHROPIC_BASE_URL="https://cc-ai.xyz"')
    expect(configText).toContain('ANTHROPIC_AUTH_TOKEN="sk-claude-client"')
    expect(configText).not.toContain('experimental_bearer_token')
    expect(configText).not.toContain('OPENAI_API_KEY')
  })

  it('keeps OpenAI OpenCode tab on opencode.json instead of Codex config', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-opencode-client',
        baseUrl: 'https://cc-ai.xyz/v1',
        platform: 'openai',
        allowMessagesDispatch: true
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const opencodeTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.opencode')
    )
    expect(opencodeTab).toBeDefined()
    await opencodeTab!.trigger('click')
    await nextTick()

    const codeBlocks = wrapper.findAll('pre code')
    expect(codeBlocks).toHaveLength(1)
    expect(wrapper.text()).toContain('opencode.json')
    expect(wrapper.text()).not.toContain('~/.codex/config.toml')
    expect(wrapper.text()).not.toContain('auth.json')

    const configText = codeBlocks[0].text()
    expect(configText).toContain('"ccai"')
    expect(configText).toContain('"baseURL": "https://cc-ai.xyz/v1"')
    expect(configText).toContain('"apiKey": "sk-opencode-client"')
    expect(configText).toContain('"model": "ccai/gpt-5.5"')
    expect(configText).not.toContain('experimental_bearer_token')
    expect(configText).not.toContain('OPENAI_API_KEY')
  })

  it('renders OpenAI Windows config path with Windows separators', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-windows',
        baseUrl: 'https://example.com/v1',
        platform: 'openai'
      },
      global: {
        stubs: {
          BaseDialog: {
            template: '<div><slot /><slot name="footer" /></div>'
          },
          Icon: {
            template: '<span />'
          }
        }
      }
    })

    const windowsTab = wrapper.findAll('button').find((button) =>
      button.text().includes('Windows')
    )
    expect(windowsTab).toBeDefined()
    await windowsTab!.trigger('click')
    await nextTick()

    expect(wrapper.text()).toContain('%userprofile%\\.codex\\config.toml')
    expect(wrapper.text()).not.toContain('%userprofile%\\.codex/config.toml')
  })

  it('keeps OpenAI config guidance free of legacy auth file and env-token wording', () => {
    const guidance = [
      zh.keys.useKeyModal.openai.description,
      zh.keys.useKeyModal.openai.configTomlHint,
      zh.keys.useKeyModal.openai.note,
      zh.keys.useKeyModal.openai.noteWindows,
      en.keys.useKeyModal.openai.description,
      en.keys.useKeyModal.openai.configTomlHint,
      en.keys.useKeyModal.openai.note,
      en.keys.useKeyModal.openai.noteWindows
    ].join('\n')

    expect(guidance).toContain('config.toml')
    expect(guidance).not.toContain('auth.json')
    expect(guidance).not.toContain('OPENAI_API_KEY')
    expect(guidance).not.toContain('ANTHROPIC_AUTH_TOKEN')
  })

  function mountOpenAI(apiKey = 'sk-openai-test', baseUrl = 'https://cc-ai.xyz/v1') {
    return mount(UseKeyModal, {
      props: { show: true, apiKey, baseUrl, platform: 'openai' },
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          Icon: { template: '<span />' }
        }
      }
    })
  }

  function catalogConfig(wrapper: ReturnType<typeof mountOpenAI>) {
    return wrapper.findAll('pre code')
      .map((code) => code.text())
      .find((content) => content.includes('[model_providers.ccai]'))
  }

  afterEach(() => {
    vi.unstubAllGlobals()
    saveAsMock.mockClear()
  })

  // Scenario: API Key users fetch the group Codex manifest and reference it from config.toml.
  it('offers a downloadable Codex model catalog for OpenAI groups', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ models: [{ slug: 'gpt-5.6-sol' }, { slug: 'gpt-5.5' }] })
    })
    vi.stubGlobal('fetch', fetchMock)

    const wrapper = mountOpenAI()

    const config = catalogConfig(wrapper)
    expect(config).toContain('model_catalog_json = "~/.codex/codex-models.json"')
    expect(wrapper.get('[data-testid="codex-model-catalog"]').text())
      .toContain('keys.useKeyModal.codexModelCatalog.fetch')

    await wrapper.get('[data-testid="codex-model-catalog-fetch"]').trigger('click')
    await flushPromises()

    expect(fetchMock).toHaveBeenCalledWith(
      'https://cc-ai.xyz/v1/models?client_version=0.147.0',
      expect.objectContaining({
        headers: expect.objectContaining({ Authorization: 'Bearer sk-openai-test' })
      })
    )
    expect(wrapper.get('[data-testid="codex-model-catalog"]').text())
      .toContain('keys.useKeyModal.codexModelCatalog.download')

    const downloadButton = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.codexModelCatalog.download')
    )
    expect(downloadButton).toBeDefined()
    await downloadButton!.trigger('click')
    expect(saveAsMock).toHaveBeenCalledWith(expect.any(Blob), 'codex-models.json')

    const windowsTab = wrapper.findAll('button').find((button) => button.text().trim() === 'Windows')
    expect(windowsTab).toBeDefined()
    await windowsTab!.trigger('click')
    await nextTick()

    const windowsConfig = catalogConfig(wrapper)
    expect(windowsConfig).toContain(
      'model_catalog_json = "%userprofile%\\\\.codex\\\\codex-models.json"'
    )
  })

  // Scenario: the routed catalog defines the default Codex model when the old default is absent.
  it('selects the first catalog model when the preferred model is not in the catalog', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ models: [{ slug: 'gpt-5.6-sol' }, { slug: 'gpt-5.6' }] })
    }))

    const wrapper = mountOpenAI()
    expect(catalogConfig(wrapper)).toContain('model = "gpt-6.1-sol"')

    await wrapper.get('[data-testid="codex-model-catalog-fetch"]').trigger('click')
    await flushPromises()
    await nextTick()

    const config = catalogConfig(wrapper)
    expect(config).toContain('model = "gpt-5.6-sol"')
    expect(config).toContain('review_model = "gpt-5.6-sol"')
    expect(config).not.toContain('model = "gpt-6.1-sol"')
  })

  // Scenario: keep the platform-preferred model when the downloaded catalog contains it.
  it('keeps the preferred Codex model when it exists in the catalog', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => ({ models: [{ slug: 'gpt-6.1-sol' }, { slug: 'gpt-5.5' }] })
    }))

    const wrapper = mountOpenAI()
    await wrapper.get('[data-testid="codex-model-catalog-fetch"]').trigger('click')
    await flushPromises()
    await nextTick()

    const config = catalogConfig(wrapper)
    expect(config).toContain('model = "gpt-6.1-sol"')
    expect(config).toContain('review_model = "gpt-6.1-sol"')
  })

  // Scenario: GPT-5.6 aliases are available in the copyable OpenCode configuration.
  it('includes GPT-5.6 Sol, Terra and Luna in the OpenCode configuration', async () => {
    const wrapper = mountOpenAI()
    const openCodeTab = wrapper.findAll('button').find((button) =>
      button.text().includes('keys.useKeyModal.cliTabs.opencode')
    )
    expect(openCodeTab).toBeDefined()
    await openCodeTab!.trigger('click')
    await nextTick()

    const content = wrapper.findAll('pre code')
      .map((code) => code.text())
      .find((text) => text.includes('"$schema"'))
    expect(content).toBeDefined()
    const config = JSON.parse(content!)
    const models = config.provider.ccai.models

    expect(models['gpt-5.6-sol']).toMatchObject({
      name: 'GPT-5.6 Sol',
      limit: { context: 1050000, output: 128000 }
    })
    expect(models['gpt-5.6-terra']).toMatchObject({ name: 'GPT-5.6 Terra' })
    expect(models['gpt-5.6-luna']).toMatchObject({ name: 'GPT-5.6 Luna' })
    expect(models['gpt-6.1-sol']).toMatchObject({
      name: 'GPT-6.1 Sol',
      limit: { context: 1050000, output: 128000 }
    })
    expect(models['gpt-6.1-sol'].variants).not.toHaveProperty('none')
    expect(models['gpt-6']).toEqual({
      name: 'GPT-6 (Astra)',
      limit: { context: 1050000, output: 128000 },
      options: { store: false },
      variants: { low: {}, medium: {}, high: {}, xhigh: {}, max: {} }
    })
    expect(models['gpt-6-astra']).toEqual({
      name: 'GPT-6 Astra',
      limit: { context: 1050000, output: 128000 },
      options: { store: false },
      variants: { low: {}, medium: {}, high: {}, xhigh: {}, max: {} }
    })
  })

})
