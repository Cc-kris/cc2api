import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const {
  previewMock,
  syncSavedMock,
  getDefaultMappingMock,
  showErrorMock,
  showSuccessMock,
  showInfoMock
} = vi.hoisted(() => ({
  previewMock: vi.fn(),
  syncSavedMock: vi.fn(),
  getDefaultMappingMock: vi.fn(),
  showErrorMock: vi.fn(),
  showSuccessMock: vi.fn(),
  showInfoMock: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: vi.fn(),
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      fetchUpstreamModels: vi.fn().mockResolvedValue([]),
      syncUpstreamModelsPreview: previewMock,
      getGrokMediaEligibility: vi.fn()
    },
    settings: {
      getWebSearchEmulationConfig: async () => ({ enabled: false }),
      getSettings: async () => ({})
    },
    tlsFingerprintProfiles: { list: async () => [] }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  accountsAPI: {
    syncUpstreamModels: syncSavedMock,
    syncUpstreamModelsPreview: previewMock
  },
  getAntigravityDefaultModelMapping: getDefaultMappingMock,
  getById: vi.fn(),
  syncUpstreamModels: syncSavedMock,
  syncUpstreamModelsPreview: previewMock
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showSuccess: showSuccessMock,
    showInfo: showInfoMock
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ isSimpleMode: true })
}))

import ModelWhitelistSelector from '../ModelWhitelistSelector.vue'
import CreateAccountModal from '../CreateAccountModal.vue'
import { clearAntigravityDefaultMappingsCache } from '@/composables/useModelWhitelist'
import { isValidAntigravityPreviewGatewayUrl } from '../upstreamModelPreview'

function makeI18n(locale: 'zh' | 'en' = 'zh') {
  return createI18n({ legacy: false, locale, fallbackLocale: 'en', messages: { en, zh } })
}

function mountSelector(props: Record<string, unknown>, locale: 'zh' | 'en' = 'zh') {
  return mount(ModelWhitelistSelector, {
    props: {
      modelValue: [],
      ...props
    } as any,
    global: {
      plugins: [makeI18n(locale)],
      stubs: {
        ModelIcon: true,
        Icon: true
      }
    }
  })
}

function mountCreateModal(locale: 'zh' | 'en' = 'zh') {
  return mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: {
      plugins: [makeI18n(locale)],
      stubs: {
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        Icon: true,
        Select: true,
        ProxySelector: true,
        GroupSelector: true,
        OAuthAuthorizationFlow: true,
        ProxyAdBanner: true,
        ConfirmDialog: true,
        WebSearchEmulationField: true,
        CNQuotaFields: true,
        OllamaCloudSessionField: true,
        ModelIcon: true
      }
    }
  })
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

describe('V09-T67a pre-creation model preview (AC176, AC232)', () => {
  beforeEach(() => {
    clearAntigravityDefaultMappingsCache()
    previewMock.mockReset()
    syncSavedMock.mockReset()
    getDefaultMappingMock.mockReset().mockResolvedValue({})
    showErrorMock.mockReset()
    showSuccessMock.mockReset()
    showInfoMock.mockReset()
  })

  afterEach(() => {
    clearAntigravityDefaultMappingsCache()
  })

  it('validates Antigravity preview gateway URLs strictly', () => {
    expect(isValidAntigravityPreviewGatewayUrl('https://gateway.example.com/antigravity')).toBe(true)
    expect(isValidAntigravityPreviewGatewayUrl('https://gateway.example.com/v1/antigravity/')).toBe(true)
    expect(isValidAntigravityPreviewGatewayUrl('https://cloudcode-pa.googleapis.com')).toBe(false)
    expect(isValidAntigravityPreviewGatewayUrl('https://cloudcode-pa.googleapis.com/antigravity')).toBe(false)
    expect(isValidAntigravityPreviewGatewayUrl('http://gateway.example.com/antigravity')).toBe(false)
    expect(isValidAntigravityPreviewGatewayUrl('https://gateway.example.com/v1')).toBe(false)
    expect(isValidAntigravityPreviewGatewayUrl('https://user:pass@gateway.example.com/antigravity')).toBe(false)
    expect(isValidAntigravityPreviewGatewayUrl('https://gateway.example.com/antigravity?x=1')).toBe(false)
    expect(isValidAntigravityPreviewGatewayUrl('https://gateway.example.com/antigravity#frag')).toBe(false)
  })

  it('supports all 5 apikey platforms and merges previewed models without overwriting manual selections', async () => {
    const cases: Array<{ platform: string; baseUrl?: string; returned: string[] }> = [
      { platform: 'anthropic', baseUrl: 'https://api.anthropic.com', returned: ['claude-sonnet-4-5'] },
      { platform: 'openai', baseUrl: 'https://api.openai.com', returned: ['gpt-5.4-preview'] },
      { platform: 'gemini', baseUrl: 'https://generativelanguage.googleapis.com', returned: ['gemini-2.5-pro'] },
      { platform: 'antigravity', baseUrl: 'https://gateway.example.com/antigravity', returned: ['claude-opus-4-6'] },
      { platform: 'grok', baseUrl: 'https://api.x.ai/v1', returned: ['grok-4'] }
    ]

    for (const c of cases) {
      previewMock.mockReset()
      previewMock.mockResolvedValueOnce({ models: c.returned })

      const wrapper = mountSelector({
        platform: c.platform,
        modelValue: ['manual-keep-model'],
        previewConfig: {
          platform: c.platform,
          type: 'apikey',
          apiKey: 'dummy-preview-credential',
          baseUrl: c.baseUrl,
          proxyId: 3
        }
      })

      try {
        const btn = wrapper.get('[data-testid="preview-upstream-models-btn"]')
        expect(btn.attributes('disabled')).toBeUndefined()
        await btn.trigger('click')
        await flushPromises()

        expect(previewMock).toHaveBeenCalledTimes(1)
        expect(previewMock.mock.calls[0][0]).toEqual({
          platform: c.platform,
          type: 'apikey',
          api_key: 'dummy-preview-credential',
          base_url: c.baseUrl,
          proxy_id: 3
        })
        expect(syncSavedMock).not.toHaveBeenCalled()
        expect(wrapper.emitted('update:modelValue')).toEqual([
          [['manual-keep-model', ...c.returned]]
        ])
        expect(wrapper.emitted('previewed')?.[0]).toEqual([
          { platform: c.platform, result: { models: c.returned } }
        ])
      } finally {
        wrapper.unmount()
      }
    }
  })

  it('disables preview with hint and makes zero API calls for unsupported platforms and non-apikey types', async () => {
    const unsupportedPlatforms = ['kimi', 'zhipu', 'deepseek', 'seedace', 'ollama', 'composite']
    for (const platform of unsupportedPlatforms) {
      const wrapper = mountSelector({
        platform,
        modelValue: ['manual-model'],
        previewConfig: {
          platform,
          type: 'apikey',
          apiKey: 'dummy-preview-credential'
        }
      })
      try {
        const btn = wrapper.get('[data-testid="preview-upstream-models-btn"]')
        expect(btn.attributes('disabled')).toBeDefined()
        expect(wrapper.find('[data-testid="preview-upstream-models-unsupported"]').exists()).toBe(true)
        await btn.trigger('click')
        await flushPromises()
        expect(previewMock).not.toHaveBeenCalled()
      } finally {
        wrapper.unmount()
      }
    }

    const unsupportedTypes = ['oauth', 'setup-token', 'service_account', 'upstream', 'bedrock']
    for (const type of unsupportedTypes) {
      const wrapper = mountSelector({
        platform: 'openai',
        modelValue: ['manual-model'],
        previewConfig: {
          platform: 'openai',
          type,
          apiKey: 'dummy-preview-credential'
        }
      })
      try {
        const btn = wrapper.get('[data-testid="preview-upstream-models-btn"]')
        expect(btn.attributes('disabled')).toBeDefined()
        expect(wrapper.find('[data-testid="preview-upstream-models-unsupported"]').exists()).toBe(true)
        await btn.trigger('click')
        await flushPromises()
        expect(previewMock).not.toHaveBeenCalled()
      } finally {
        wrapper.unmount()
      }
    }
  })

  it('preserves existing manual whitelist on empty preview and never echoes plaintext api_key on 400/403/502 errors', async () => {
    const secret = 'ultra-unique-secret-token-98765'

    // Empty result must not emit update:modelValue
    previewMock.mockResolvedValueOnce({ models: [] })
    const emptyWrapper = mountSelector({
      platform: 'openai',
      modelValue: ['manual-1', 'manual-2'],
      previewConfig: { platform: 'openai', type: 'apikey', apiKey: secret, baseUrl: 'https://api.openai.com' }
    })
    await emptyWrapper.get('[data-testid="preview-upstream-models-btn"]').trigger('click')
    await flushPromises()
    expect(emptyWrapper.emitted('update:modelValue')).toBeUndefined()
    expect(showInfoMock).toHaveBeenCalledTimes(1)
    expect(emptyWrapper.html()).not.toContain(secret)
    emptyWrapper.unmount()

    // Error cases: 400 configuration (with reflected secret), 400 unsupported, 403 FORBIDDEN, 502 upstream
    const errors = [
      { status: 400, reason: 'configuration', message: `bad url with ${secret}` },
      { status: 400, reason: 'unsupported', message: `unsupported ${secret}` },
      { status: 403, code: 'FORBIDDEN', message: `restricted ${secret}` },
      { status: 502, reason: 'upstream', message: `gateway failed ${secret}` }
    ]

    for (const err of errors) {
      previewMock.mockReset()
      showErrorMock.mockReset()
      previewMock.mockRejectedValueOnce(err)

      const wrapper = mountSelector({
        platform: 'openai',
        modelValue: ['manual-keep'],
        previewConfig: { platform: 'openai', type: 'apikey', apiKey: secret, baseUrl: 'https://api.openai.com' }
      })

      try {
        await wrapper.get('[data-testid="preview-upstream-models-btn"]').trigger('click')
        await flushPromises()

        expect(wrapper.emitted('update:modelValue')).toBeUndefined()
        const errorText = wrapper.get('[data-testid="upstream-sync-error"]').text()
        expect(errorText.length).toBeGreaterThan(0)
        expect(errorText).not.toContain(secret)
        expect(showErrorMock).toHaveBeenCalledTimes(1)
        expect(String(showErrorMock.mock.calls[0][0])).not.toContain(secret)
      } finally {
        wrapper.unmount()
      }
    }

    // Even if backend somehow echoed the secret inside models[], filter it out
    previewMock.mockResolvedValueOnce({ models: [`echo-${secret}`, 'gpt-5.4'] })
    const sanitizeWrapper = mountSelector({
      platform: 'openai',
      modelValue: ['manual-keep'],
      previewConfig: { platform: 'openai', type: 'apikey', apiKey: secret }
    })
    await sanitizeWrapper.get('[data-testid="preview-upstream-models-btn"]').trigger('click')
    await flushPromises()
    expect(sanitizeWrapper.emitted('update:modelValue')).toEqual([[['manual-keep', 'gpt-5.4']]])
    expect(sanitizeWrapper.html()).not.toContain(secret)
    sanitizeWrapper.unmount()
  })

  it('deduplicates rapid clicks and drops stale responses on platform switch, resetKey change, or unmount', async () => {
    const first = deferred<{ models: string[] }>()
    previewMock.mockReturnValueOnce(first.promise)

    const wrapper = mountSelector({
      platform: 'openai',
      modelValue: ['manual-openai'],
      previewConfig: {
        platform: 'openai',
        type: 'apikey',
        apiKey: 'dummy-preview-credential',
        resetKey: 1
      }
    })

    // Rapid double-click must only fire 1 request
    const btn = wrapper.get('[data-testid="preview-upstream-models-btn"]')
    await btn.trigger('click')
    await btn.trigger('click')
    expect(previewMock).toHaveBeenCalledTimes(1)
    expect(btn.attributes('disabled')).toBeDefined()
    const signal = previewMock.mock.calls[0][1] as AbortSignal
    expect(signal.aborted).toBe(false)

    // Switch platform while pending -> aborts and ignores stale reply
    await wrapper.setProps({
      platform: 'anthropic',
      modelValue: ['manual-anthropic'],
      previewConfig: {
        platform: 'anthropic',
        type: 'apikey',
        apiKey: 'dummy-preview-credential',
        resetKey: 1
      }
    })
    expect(signal.aborted).toBe(true)

    first.resolve({ models: ['stale-openai-model'] })
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    expect(showSuccessMock).not.toHaveBeenCalled()

    // Close/reopen via resetKey invalidates pending reply
    const second = deferred<{ models: string[] }>()
    previewMock.mockReturnValueOnce(second.promise)
    await wrapper.get('[data-testid="preview-upstream-models-btn"]').trigger('click')
    await wrapper.setProps({
      previewConfig: {
        platform: 'anthropic',
        type: 'apikey',
        apiKey: 'dummy-preview-credential',
        resetKey: 2
      }
    })
    second.resolve({ models: ['stale-before-close'] })
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()

    // Unmount invalidates pending reply
    const third = deferred<{ models: string[] }>()
    previewMock.mockReturnValueOnce(third.promise)
    await wrapper.get('[data-testid="preview-upstream-models-btn"]').trigger('click')
    wrapper.unmount()
    third.resolve({ models: ['stale-after-unmount'] })
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
  })

  it('integrates with CreateAccountModal for Antigravity upstream gateway vs OAuth, domestic block, and API key preview', async () => {
    const wrapper = mountCreateModal('zh')
    await flushPromises()
    const vm = wrapper.vm as any

    // 1. OpenAI API Key preview inside CreateAccountModal
    vm.form.platform = 'openai'
    await flushPromises()
    vm.accountCategory = 'apikey'
    vm.apiKeyValue = 'test-openai-preview-key'
    vm.apiKeyBaseUrl = 'https://api.openai.com'
    vm.allowedModels = ['manual-openai-model']
    await flushPromises()

    previewMock.mockResolvedValueOnce({ models: ['gpt-5.4-preview'] })
    await wrapper.get('[data-testid="preview-upstream-models-btn"]').trigger('click')
    await flushPromises()
    expect(previewMock).toHaveBeenCalledTimes(1)
    expect(previewMock.mock.calls[0][0]).toEqual({
      platform: 'openai',
      type: 'apikey',
      api_key: 'test-openai-preview-key',
      base_url: 'https://api.openai.com'
    })
    expect(vm.allowedModels).toEqual(['manual-openai-model', 'gpt-5.4-preview'])

    // 2. Domestic platform (kimi) disables preview and makes zero requests
    previewMock.mockReset()
    vm.form.platform = 'kimi'
    vm.apiKeyValue = 'test-kimi-key'
    await flushPromises()
    expect(wrapper.get('[data-testid="preview-upstream-models-btn"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="preview-upstream-models-unsupported"]').exists()).toBe(true)
    await wrapper.get('[data-testid="preview-upstream-models-btn"]').trigger('click')
    expect(previewMock).not.toHaveBeenCalled()

    // 3. Antigravity OAuth disables preview with unsupported hint
    vm.form.platform = 'antigravity'
    await flushPromises()
    expect(vm.antigravityAccountType).toBe('oauth')
    expect(wrapper.get('[data-testid="antigravity-preview-upstream-models-btn"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="antigravity-preview-upstream-models-unsupported"]').exists()).toBe(true)

    // 4. Antigravity upstream rejects official Cloud Code URL and accepts /antigravity gateway
    vm.antigravityAccountType = 'upstream'
    vm.upstreamApiKey = 'test-ag-preview-key'
    vm.upstreamBaseUrl = 'https://cloudcode-pa.googleapis.com'
    vm.antigravityModelMappings = [{ from: 'manual-ag', to: 'manual-ag-target' }]
    await flushPromises()
    expect(wrapper.get('[data-testid="antigravity-preview-upstream-models-btn"]').attributes('disabled')).toBeDefined()
    expect(wrapper.find('[data-testid="antigravity-preview-upstream-models-hint"]').exists()).toBe(true)

    vm.upstreamBaseUrl = 'https://proxy.example.com/antigravity'
    await flushPromises()
    expect(wrapper.get('[data-testid="antigravity-preview-upstream-models-btn"]').attributes('disabled')).toBeUndefined()

    previewMock.mockResolvedValueOnce({ models: ['claude-opus-4-6'] })
    await wrapper.get('[data-testid="antigravity-preview-upstream-models-btn"]').trigger('click')
    await flushPromises()
    expect(vm.antigravityModelMappings).toEqual([
      { from: 'manual-ag', to: 'manual-ag-target' },
      { from: 'claude-opus-4-6', to: 'claude-opus-4-6' }
    ])

    // 5. Empty Antigravity preview & close modal race do not overwrite manual mappings
    previewMock.mockResolvedValueOnce({ models: [] })
    await wrapper.get('[data-testid="antigravity-preview-upstream-models-btn"]').trigger('click')
    await flushPromises()
    expect(vm.antigravityModelMappings).toEqual([
      { from: 'manual-ag', to: 'manual-ag-target' },
      { from: 'claude-opus-4-6', to: 'claude-opus-4-6' }
    ])

    const pendingAg = deferred<{ models: string[] }>()
    previewMock.mockReturnValueOnce(pendingAg.promise)
    await wrapper.get('[data-testid="antigravity-preview-upstream-models-btn"]').trigger('click')
    await wrapper.setProps({ show: false })
    pendingAg.resolve({ models: ['stale-ag-after-close'] })
    await flushPromises()
    expect(vm.antigravityModelMappings).toEqual([])
    wrapper.unmount()
  })
})
