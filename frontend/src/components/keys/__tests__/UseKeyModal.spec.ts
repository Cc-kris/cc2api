import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'
import { grokCodexToml } from '@/utils/grokClientConfig'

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
  function readBlob(blob: Blob): Promise<string> {
    return new Promise((resolve, reject) => {
      const reader = new FileReader()
      reader.onload = () => resolve(String(reader.result))
      reader.onerror = () => reject(reader.error)
      reader.readAsText(blob)
    })
  }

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

  it('defaults to Grok CLI with supported clients and a complete key-free configuration preview', async () => {
    const wrapper = mountGrok()
    expect(wrapper.findAll('nav[aria-label="Client"] button').map(button => button.text())).toEqual([
      'keys.useKeyModal.cliTabs.grokCli', 'keys.useKeyModal.cliTabs.claudeCode',
      'keys.useKeyModal.cliTabs.codexCli', 'keys.useKeyModal.cliTabs.opencode'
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

  it('preserves existing tutorial Codex output unless websocket v2 is explicitly requested', () => {
    const tutorial = grokCodexToml('https://example.com/v1')
    expect(tutorial).toContain('supports_websockets = false')
    expect(tutorial).not.toContain('[features]')
    expect(grokCodexToml('https://example.com/v1', true)).toBe(
      tutorial.replace('supports_websockets = false', 'supports_websockets = true') + '\n\n[features]\nresponses_websockets_v2 = true'
    )
  })

  it('offers a Grok custom Codex Responses provider with websocket v2 and no preview key', async () => {
    const wrapper = mountGrok()
    await wrapper.findAll('nav[aria-label="Client"] button')[2].trigger('click')
    expect(wrapper.text()).toContain('~/.codex/config.toml')
    const config = wrapper.findAll('pre code').find(code => code.text().includes('[model_providers.sub2api_grok]'))!.text()
    for (const value of [
      'model_context_window = 500000', 'base_url = "https://example.com/v1"',
      'env_key = "SUB2API_API_KEY"', '# experimental_bearer_token =',
      'wire_api = "responses"', 'requires_openai_auth = false', 'supports_websockets = true',
      '[features]\nresponses_websockets_v2 = true'
    ]) expect(config).toContain(value)
    expect(wrapper.find('[data-testid="codex-model-catalog"]').exists()).toBe(false)
    expect(wrapper.html()).not.toContain(key)
    expect(wrapper.text()).not.toContain('auth.json')
    expect(config).not.toContain('cc-ai.xyz')
    wrapper.unmount()
  })

  it('renders the OpenCode adapter and four model limits, then reports copy failure and retry success', async () => {
    const wrapper = mountGrok()
    await wrapper.findAll('nav[aria-label="Client"] button')[3].trigger('click')
    expect(wrapper.find('details > summary').text()).toBe('opencode.json')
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

  it.each([
    ['macOS / Linux', 'export ANTHROPIC_AUTH_TOKEN=', 'setup.sh'],
    ['Windows CMD', 'set "ANTHROPIC_AUTH_TOKEN=', 'setup.cmd'],
    ['PowerShell', '$env:ANTHROPIC_AUTH_TOKEN=', 'setup.ps1']
  ])('copies and downloads Grok Claude Code for the selected shell: %s (AC225)', async (shell, prefix, filename) => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = mountGrok()
    await wrapper.findAll('nav[aria-label="Client"] button')[1].trigger('click')
    await wrapper.findAll('nav[aria-label="Tabs"] button').find(button => button.text() === shell)!.trigger('click')
    const preview = wrapper.findAll('pre code')[0].text()
    expect(preview).toContain(prefix)
    expect(preview).toContain('YOUR_SUB2API_API_KEY')
    expect(preview).not.toContain(key)
    const settings = JSON.parse(wrapper.findAll('pre code')[1].text())
    expect(settings.$schema).toBe('https://json.schemastore.org/claude-code-settings.json')
    expect(settings.env.ANTHROPIC_BASE_URL).toBe('https://example.com')
    expect(settings.env.ANTHROPIC_AUTH_TOKEN).toBe('YOUR_SUB2API_API_KEY')
    for (const alias of ['ANTHROPIC_MODEL', 'ANTHROPIC_DEFAULT_OPUS_MODEL', 'ANTHROPIC_DEFAULT_SONNET_MODEL',
      'ANTHROPIC_DEFAULT_HAIKU_MODEL', 'ANTHROPIC_DEFAULT_FABLE_MODEL', 'CLAUDE_CODE_SUBAGENT_MODEL']) {
      expect(settings.env[alias]).toBe('grok-4.5')
      expect(preview).toContain(alias)
    }
    const actions = (label: string) => wrapper.findAll('button').filter(button => button.text() === `keys.useKeyModal.${label}`)
    await actions('copy')[0].trigger('click')
    const copied = copyToClipboard.mock.lastCall![0]
    expect(copied).toBe(preview.replace('YOUR_SUB2API_API_KEY', key))
    await actions('download')[0].trigger('click')
    expect(saveAsMock).toHaveBeenLastCalledWith(expect.any(Blob), filename)
    expect(await readBlob(saveAsMock.mock.lastCall![0])).toBe(copied)
    await actions('copy')[1].trigger('click')
    expect(JSON.parse(copyToClipboard.mock.lastCall![0]).env.ANTHROPIC_AUTH_TOKEN).toBe(key)
    await actions('download')[1].trigger('click')
    expect(saveAsMock).toHaveBeenLastCalledWith(expect.any(Blob), 'settings.json')
    expect(await readBlob(saveAsMock.mock.lastCall![0])).toBe(copyToClipboard.mock.lastCall![0])
    expect(wrapper.html()).not.toContain(key)
    expect(fetchMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it.each(['openai', 'grok', 'gemini', 'anthropic', 'antigravity', 'composite'])(
    'shows only Claude Code for a restricted %s group and responds to capability changes (AC122)', async platform => {
      const wrapper = mountGrok()
      await wrapper.setProps({ platform, claudeCodeOnly: true })
      expect(wrapper.findAll('nav[aria-label="Client"] button').map(button => button.text()))
        .toEqual(['keys.useKeyModal.cliTabs.claudeCode'])
      expect(wrapper.findAll('pre code').map(code => code.text()).join('\n')).toContain('ANTHROPIC_AUTH_TOKEN')
      expect(wrapper.findAll('pre code').map(code => code.text()).join('\n')).not.toContain('experimental_bearer_token')
      await wrapper.setProps({ claudeCodeOnly: false })
      expect(wrapper.findAll('nav[aria-label="Client"] button').length).toBeGreaterThan(1)
      wrapper.unmount()
    }
  )

  it('resets an OpenAI Claude selection when Messages dispatch is disabled', async () => {
    const wrapper = mountOpenAI()
    await wrapper.setProps({ allowMessagesDispatch: true })
    await wrapper.findAll('nav[aria-label="Client"] button').find(button => button.text().endsWith('claudeCode'))!.trigger('click')
    await wrapper.setProps({ allowMessagesDispatch: false })
    expect(wrapper.findAll('nav[aria-label="Client"] button').some(button => button.text().endsWith('claudeCode'))).toBe(false)
    expect(wrapper.findAll('pre code')[0].text()).toContain('[model_providers.OpenAI]')
    expect(wrapper.findAll('pre code')[0].text()).not.toContain('responses_websockets_v2')
    wrapper.unmount()
  })

  it('downloads the same Grok Codex configuration that is copied, without network calls', async () => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = mountGrok()
    await wrapper.findAll('nav[aria-label="Client"] button')[2].trigger('click')
    await wrapper.findAll('nav[aria-label="Tabs"] button')[1].trigger('click')
    expect(wrapper.findAll('pre code')[0].text()).toContain('$env:SUB2API_API_KEY=')
    const copies = wrapper.findAll('button').filter(button => button.text() === 'keys.useKeyModal.copy')
    const downloads = wrapper.findAll('button').filter(button => button.text() === 'keys.useKeyModal.download')
    for (const index of [0, 1]) {
      await copies[index].trigger('click')
      await downloads[index].trigger('click')
      expect(await readBlob(saveAsMock.mock.lastCall![0])).toBe(copyToClipboard.mock.lastCall![0])
    }
    expect(saveAsMock).toHaveBeenLastCalledWith(expect.any(Blob), 'config.toml')
    expect(fetchMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('keeps tab rows scrollable and full filenames available through an operable disclosure', () => {
    const wrapper = mountGrok()
    for (const row of wrapper.findAll('nav')) {
      expect(row.classes()).toContain('overflow-x-auto')
      for (const button of row.findAll('button')) expect(button.classes()).toContain('shrink-0')
    }
    const path = wrapper.findAll('details').find(details => details.text().includes('~/.grok/config.toml'))!
    expect(path.get('summary').classes()).toContain('truncate')
    expect(path.get('p').text()).toBe('~/.grok/config.toml')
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
    expect(configText).toContain('model_provider = "OpenAI"')
    expect(configText).toContain('model = "gpt-5.5"')
    expect(configText).toContain('experimental_bearer_token = "sk-test"')
    expect(configText).toContain('base_url = "https://cc-ai.xyz/v1"')
    expect(configText).not.toContain('/v1/v1')
    expect(configText).not.toContain('model_catalog_json')
    expect(configText).toContain('requires_openai_auth = false')
    expect(configText).toContain('"x-openai-actor-authorization" = "local-image-extension"')
    expect(configText).not.toContain('OPENAI_API_KEY')
  })

  it('supports toggling between inline API key mode and legacy auth.json mode for OpenAI', async () => {
    const wrapper = mount(UseKeyModal, {
      props: {
        show: true,
        apiKey: 'sk-legacy-test',
        baseUrl: 'https://example.com',
        platform: 'openai'
      },
      global: {
        stubs: {
          BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
          Icon: { template: '<span />' }
        }
      }
    })

    expect(wrapper.get('[data-testid="codex-auth-mode-api-key"]').attributes('aria-checked')).toBe('true')
    await wrapper.get('[data-testid="codex-auth-mode-legacy"]').trigger('click')
    await nextTick()

    expect(wrapper.get('[data-testid="codex-auth-mode-legacy"]').attributes('aria-checked')).toBe('true')
    const blocks = wrapper.findAll('pre code').map((code) => code.text())
    expect(blocks).toHaveLength(2)
    expect(blocks[0]).toContain('base_url = "https://example.com/v1"')
    expect(blocks[0]).toContain('requires_openai_auth = true')
    expect(blocks[0]).not.toContain('experimental_bearer_token')
    expect(blocks[0]).not.toContain('model_catalog_json')
    expect(blocks[1]).toContain('"OPENAI_API_KEY": "sk-legacy-test"')
    expect(wrapper.find('[data-testid="codex-api-key-restart-notice"]').exists()).toBe(false)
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
    expect(configText).toContain('model_provider = "OpenAI"')
    expect(configText).toContain('model = "gpt-5.5"')
    expect(configText).toContain('experimental_bearer_token = "sk-ws-test"')
    expect(configText).toContain('base_url = "https://other.example/v1"')
    expect(configText).not.toContain('/v1/v1')
    expect(configText).not.toContain('model_catalog_json')
    expect(configText).toContain('supports_websockets = true')
    expect(configText).toContain('responses_websockets_v2 = true')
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

  function mountOpenAI(apiKey = 'sk-openai-test', baseUrl = 'https://cc-ai.xyz/v1', platform: 'openai' | 'composite' = 'openai') {
    return mount(UseKeyModal, {
      props: { show: true, apiKey, baseUrl, platform },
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
      .find((content) => content.includes('[model_providers.OpenAI]'))
  }

  afterEach(() => {
    vi.unstubAllGlobals()
    saveAsMock.mockClear()
  })

  const mountComposite = () => mountOpenAI('sk-composite-test', 'https://gateway.example/v1/', 'composite')
  const catalogSelector = '[data-testid="codex-model-catalog"]'
  const fetchSelector = '[data-testid="codex-model-catalog-fetch"]'

  it('downloads the composite catalog, defaults to remote mode, and uses ~/ for Windows local file mode (AC09, R44)', async () => {
    const models = [
      { slug: 'deepseek-v4', display_name: 'DeepSeek', context_window: 128000 },
      { slug: 'gpt-5.5' },
      { slug: 'grok-4.5' },
      { slug: 'my-public-alias' }
    ]
    const fetchMock = vi.fn().mockResolvedValue({ ok: true, text: async () => JSON.stringify({ models }) })
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = mountComposite()
    expect(wrapper.get('nav[aria-label="Client"] [aria-pressed="true"]').text()).toBe('keys.useKeyModal.cliTabs.codexCli')
    expect(wrapper.find('pre').exists()).toBe(false)
    expect(fetchMock).not.toHaveBeenCalled()
    await wrapper.get(fetchSelector).trigger('click')
    await flushPromises()
    expect(fetchMock).toHaveBeenCalledWith('https://gateway.example/v1/models?client_version=0.158.0',
      expect.objectContaining({ headers: expect.objectContaining({ Authorization: 'Bearer sk-composite-test' }) }))
    const catalog = wrapper.get(catalogSelector)
    expect(catalog.findAll('li').map(item => item.text())).toEqual(models.map(model => model.slug))
    expect(wrapper.html()).not.toContain('sk-composite-test')
    await catalog.get('button').trigger('click')
    expect(saveAsMock).toHaveBeenLastCalledWith(expect.any(Blob), 'codex-models.json')
    expect(JSON.parse(await readBlob(saveAsMock.mock.lastCall![0]))).toEqual({ models })

    const action = (label: string) => wrapper.findAll('button').find(button => button.text() === `keys.useKeyModal.${label}`)!
    // Default remote mode (Codex 0.156.0+)
    await action('download').trigger('click')
    expect(saveAsMock).toHaveBeenLastCalledWith(expect.any(Blob), 'config.toml')
    const remoteConfig = await readBlob(saveAsMock.mock.lastCall![0])
    expect(remoteConfig).toContain('model = "deepseek-v4"\nreview_model = "deepseek-v4"')
    expect(remoteConfig).toContain('model_catalog_url = "https://gateway.example/backend-api/codex/models"')
    expect(remoteConfig).toContain('api_key_model_discovery = true')
    expect(remoteConfig).not.toContain('model_catalog_json')
    expect(remoteConfig).toContain('base_url = "https://gateway.example/v1"')
    expect(remoteConfig).toContain('experimental_bearer_token = "sk-composite-test"')
    expect(remoteConfig).toContain('wire_api = "responses"')
    await action('copy').trigger('click')
    expect(copyToClipboard).toHaveBeenLastCalledWith(remoteConfig, 'keys.copied')

    // Switch to local file mode preserves catalog state and uses ~/.codex/codex-models.json on Windows too
    await wrapper.get('[data-testid="codex-model-catalog-mode"]').setValue('file')
    await action('cliTabs.codexCliWs').trigger('click')
    await wrapper.findAll('button').find(button => button.text() === 'Windows')!.trigger('click')
    await action('download').trigger('click')
    const wsConfig = await readBlob(saveAsMock.mock.lastCall![0])
    expect(wsConfig).toContain('model_catalog_json = "~/.codex/codex-models.json"')
    expect(wsConfig).not.toContain('%userprofile%')
    expect(wrapper.get(catalogSelector).text()).toContain('%userprofile%\\.codex\\codex-models.json')
    expect(wsConfig).toContain('supports_websockets = true\n\n[features]\nresponses_websockets_v2 = true')
    expect(fetchMock).toHaveBeenCalledTimes(1)

    // Switching back to remote mode preserves catalog state and restores /backend-api/codex/models
    await wrapper.get('[data-testid="codex-model-catalog-mode"]').setValue('remote')
    await action('download').trigger('click')
    const backToRemoteConfig = await readBlob(saveAsMock.mock.lastCall![0])
    expect(backToRemoteConfig).toContain('model_catalog_url = "https://gateway.example/backend-api/codex/models"')
    expect(backToRemoteConfig).toContain('api_key_model_discovery = true')
    expect(backToRemoteConfig).not.toContain('model_catalog_json')
    expect(fetchMock).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('auto-switches composite catalog to local file mode when payload exceeds 1 MiB', async () => {
    const bigDescription = 'x'.repeat(1024 * 1024 + 64)
    const raw = JSON.stringify({ models: [{ slug: 'big-model', description: bigDescription }] })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, text: async () => raw }))

    const wrapper = mountComposite()
    await wrapper.get(fetchSelector).trigger('click')
    await flushPromises()

    expect((wrapper.get('[data-testid="codex-model-catalog-mode"]').element as HTMLSelectElement).value).toBe('file')
    expect(wrapper.find('[data-testid="codex-model-catalog-oversized"]').exists()).toBe(true)
    expect(wrapper.get(catalogSelector).text()).toContain('keys.useKeyModal.codexModelCatalog.download')
    const remoteOption = wrapper.get('[data-testid="codex-model-catalog-mode"] option[value="remote"]')
    expect((remoteOption.element as HTMLOptionElement).disabled).toBe(true)
    wrapper.unmount()
  })

  it.each([
    ['missing models', { data: [] }],
    ['empty model list', { models: [] }],
    ['missing slug', { models: [{ slug: 'valid' }, { display_name: 'missing' }] }],
    ['blank slug', { models: [{ slug: '  ' }] }],
    ['request failure', null]
  ])('withholds both composite downloads on %s and retries without a fallback model', async (_, payload) => {
    const fetchMock = vi.fn()
      .mockResolvedValueOnce({ ok: payload !== null, status: 503, text: async () => JSON.stringify(payload) })
      .mockResolvedValueOnce({ ok: true, text: async () => JSON.stringify({ models: [{ slug: 'grok-only' }] }) })
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = mountComposite()
    await wrapper.get(fetchSelector).trigger('click')
    await flushPromises()
    expect(wrapper.get(catalogSelector).text()).toContain('keys.useKeyModal.codexModelCatalog.errorDescription')
    expect(wrapper.get(fetchSelector).text()).toContain('keys.useKeyModal.codexModelCatalog.retry')
    expect(wrapper.text()).not.toContain('download')
    expect(wrapper.find('pre').exists()).toBe(false)
    await wrapper.get(fetchSelector).trigger('click')
    await flushPromises()
    expect(wrapper.get('pre code').text()).toContain('model = "grok-only"')
    await wrapper.setProps({ apiKey: 'sk-other-group' })
    expect(wrapper.text()).not.toContain('grok-only')
    expect(wrapper.find('pre').exists()).toBe(false)
    wrapper.unmount()
  })

  it('ignores a late composite response after changing groups and preserves the OpenAI default', async () => {
    let finish!: (response: unknown) => void
    const fetchMock = vi.fn(() => new Promise(resolve => { finish = resolve }))
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = mountComposite()
    await wrapper.get(fetchSelector).trigger('click')
    expect(wrapper.get(fetchSelector).attributes('disabled')).toBeDefined()
    await wrapper.setProps({ platform: 'openai', apiKey: 'sk-other' })
    finish({ ok: true, text: async () => JSON.stringify({ models: [{ slug: 'stale-alias' }] }) })
    await flushPromises()
    expect(catalogConfig(wrapper)).toContain('model = "gpt-5.5"')
    expect(wrapper.text()).not.toContain('stale-alias')
    expect(wrapper.find(catalogSelector).exists()).toBe(false)
    expect(fetchMock).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('omits the Codex catalog for plain OpenAI groups in both transport modes and on both platforms', async () => {
    const fetchMock = vi.fn()
    vi.stubGlobal('fetch', fetchMock)
    const wrapper = mountOpenAI()

    for (const transport of ['keys.useKeyModal.cliTabs.codexCli', 'keys.useKeyModal.cliTabs.codexCliWs']) {
      await wrapper.findAll('button').find((button) => button.text().trim() === transport)!.trigger('click')
      for (const os of ['macOS / Linux', 'Windows']) {
        await wrapper.findAll('button').find((button) => button.text().trim() === os)!.trigger('click')
        const configToml = catalogConfig(wrapper)
        expect(configToml).toContain('model = "gpt-5.5"')
        expect(configToml).not.toContain('model_catalog_json')
        expect(configToml).not.toContain('/v1/v1')
        expect(wrapper.find('[data-testid="codex-model-catalog"]').exists()).toBe(false)
      }
    }
    expect(fetchMock).not.toHaveBeenCalled()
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
