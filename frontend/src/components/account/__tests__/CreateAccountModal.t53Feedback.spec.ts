import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const {
  createAccountMock,
  getDefaultMappingMock,
  showErrorMock,
  showSuccessMock
} = vi.hoisted(() => ({
  createAccountMock: vi.fn(),
  getDefaultMappingMock: vi.fn(),
  showErrorMock: vi.fn(),
  showSuccessMock: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: createAccountMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      fetchUpstreamModels: vi.fn().mockResolvedValue([]),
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
  getAntigravityDefaultModelMapping: getDefaultMappingMock,
  getById: vi.fn(),
  syncUpstreamModels: vi.fn()
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showSuccess: showSuccessMock,
    showInfo: vi.fn()
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ isSimpleMode: true })
}))

import CreateAccountModal from '../CreateAccountModal.vue'
import { clearAntigravityDefaultMappingsCache } from '@/composables/useModelWhitelist'
import { addMonthsToTimestamp } from '@/utils/format'

function mountCreateModal(locale: 'en' | 'zh' = 'zh') {
  return mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: {
      plugins: [createI18n({ legacy: false, locale, fallbackLocale: 'en', messages: { en, zh } })],
      stubs: {
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        Icon: true,
        Select: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        OAuthAuthorizationFlow: true,
        ProxyAdBanner: true,
        ConfirmDialog: true,
        WebSearchEmulationField: true,
        CNQuotaFields: true,
        OllamaCloudSessionField: true
      }
    }
  })
}

describe('CreateAccountModal V09-T53 feedback (AC132, AC133, AC135)', () => {
  beforeEach(() => {
    clearAntigravityDefaultMappingsCache()
    createAccountMock.mockReset()
    getDefaultMappingMock.mockReset()
    showErrorMock.mockReset()
    showSuccessMock.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
    clearAntigravityDefaultMappingsCache()
  })

  it('AC133: shows error and retry button when default mapping fetch fails, retries cleanly, and drops stale response after switch', async () => {
    getDefaultMappingMock
      .mockRejectedValueOnce({ status: 502, message: 'default mapping unavailable' })
      .mockResolvedValueOnce({ 'claude-opus-4-6': 'claude-opus-4-6-thinking' })

    const wrapper = mountCreateModal('zh')
    await flushPromises()

    ;(wrapper.vm as any).form.platform = 'antigravity'
    await flushPromises()

    expect(wrapper.get('[data-testid="antigravity-default-mappings-error"]').text()).toContain(
      'default mapping unavailable'
    )

    await wrapper.get('[data-testid="retry-antigravity-default-mappings"]').trigger('click')
    await flushPromises()

    expect(wrapper.find('[data-testid="antigravity-default-mappings-error"]').exists()).toBe(false)
    expect((wrapper.vm as any).antigravityModelMappings).toEqual([
      { from: 'claude-opus-4-6', to: 'claude-opus-4-6-thinking' }
    ])

    // Stale response after switching away from antigravity must be dropped
    let resolveStale!: (value: Record<string, string>) => void
    clearAntigravityDefaultMappingsCache()
    getDefaultMappingMock.mockReturnValueOnce(new Promise(resolve => { resolveStale = resolve }))
    ;(wrapper.vm as any).form.platform = 'openai'
    await flushPromises()
    ;(wrapper.vm as any).form.platform = 'antigravity'
    await flushPromises()
    ;(wrapper.vm as any).form.platform = 'openai'
    await flushPromises()
    resolveStale({ 'stale-from': 'stale-to' })
    await flushPromises()

    expect((wrapper.vm as any).antigravityModelMappings).toEqual([])
    wrapper.unmount()
  })

  it('AC132: surfaces field-level MODEL_MAPPING_INVALID error from plain API client rejection on create', async () => {
    createAccountMock.mockRejectedValueOnce({
      status: 400,
      reason: 'MODEL_MAPPING_INVALID',
      metadata: { field: 'credentials.model_mapping', violation: 'invalid_wildcard' }
    })

    const wrapper = mountCreateModal('zh')
    await flushPromises()

    await (wrapper.vm as any).submitCreateAccount({
      name: 'Test Account',
      platform: 'openai',
      type: 'apikey',
      credentials: {}
    })
    await flushPromises()

    expect(showErrorMock).toHaveBeenCalledWith(
      '模型映射无效（credentials.model_mapping）：通配符 * 仅允许放在源模型末尾，目标模型不能包含 *'
    )
    expect(wrapper.emitted('close')).toBeUndefined()
    wrapper.unmount()
  })

  it('AC135: expiry month/year presets update form.expires_at accurately', async () => {
    vi.useFakeTimers()
    const fixedNow = new Date(2026, 0, 31, 9, 0, 0)
    vi.setSystemTime(fixedNow)

    const wrapper = mountCreateModal('en')
    await flushPromises()

    await wrapper.get('[data-testid="expires-preset-3m"]').trigger('click')
    expect((wrapper.vm as any).form.expires_at).toBe(addMonthsToTimestamp(3, fixedNow))

    await wrapper.get('[data-testid="expires-preset-12m"]').trigger('click')
    expect((wrapper.vm as any).form.expires_at).toBe(addMonthsToTimestamp(12, fixedNow))

    await wrapper.get('[data-testid="expires-preset-clear"]').trigger('click')
    expect((wrapper.vm as any).form.expires_at).toBeNull()
    wrapper.unmount()
  })

  it('rejects invalid expiry datetime visibly and blocks submission instead of clearing expires_at', async () => {
    const wrapper = mountCreateModal('en')
    await flushPromises()

    await wrapper.get('[data-testid="expires-preset-3m"]').trigger('click')
    const initialExpiresAt = (wrapper.vm as any).form.expires_at
    expect(initialExpiresAt).not.toBeNull()

    ;(wrapper.vm as any).expiresAtInput = '2026-02-30T10:00'
    await flushPromises()

    expect((wrapper.vm as any).form.expires_at).toBe(initialExpiresAt)
    expect((wrapper.vm as any).expiresAtInvalid).toBe(true)
    expect(wrapper.get('[data-testid="expires-at-input"]').attributes('aria-invalid')).toBe('true')
    expect(wrapper.get('[data-testid="expires-at-error"]').text()).toContain(
      en.admin.accounts.expiresAtInvalid
    )
    expect(wrapper.text()).toContain('Input is interpreted in your browser time zone')

    await (wrapper.vm as any).handleSubmit()
    expect(showErrorMock).toHaveBeenCalledWith(en.admin.accounts.expiresAtInvalid)
    expect(createAccountMock).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="expires-preset-clear"]').trigger('click')
    await flushPromises()
    expect((wrapper.vm as any).expiresAtInvalid).toBe(false)
    expect((wrapper.vm as any).form.expires_at).toBeNull()
    expect(wrapper.find('[data-testid="expires-at-error"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('preserves expires_at and blocks submit on native badInput with empty DOM value', async () => {
    const wrapper = mountCreateModal('en')
    await flushPromises()

    await wrapper.get('[data-testid="expires-preset-3m"]').trigger('click')
    const initialExpiresAt = (wrapper.vm as any).form.expires_at
    expect(initialExpiresAt).not.toBeNull()

    const inputEl = wrapper.get('[data-testid="expires-at-input"]').element as HTMLInputElement
    Object.defineProperty(inputEl, 'validity', { value: { badInput: true }, configurable: true })
    inputEl.value = ''
    inputEl.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()

    expect((wrapper.vm as any).form.expires_at).toBe(initialExpiresAt)
    expect((wrapper.vm as any).expiresAtInvalid).toBe(true)
    expect(wrapper.get('[data-testid="expires-at-error"]').text()).toContain(
      en.admin.accounts.expiresAtInvalid
    )

    await (wrapper.vm as any).handleSubmit()
    expect(showErrorMock).toHaveBeenCalledWith(en.admin.accounts.expiresAtInvalid)
    expect(createAccountMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
