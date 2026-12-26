import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const {
  updateAccountMock,
  fetchUpstreamModelsMock,
  syncUpstreamModelsMock,
  showErrorMock,
  showSuccessMock,
  showInfoMock
} = vi.hoisted(() => ({
  updateAccountMock: vi.fn(),
  fetchUpstreamModelsMock: vi.fn(),
  syncUpstreamModelsMock: vi.fn(),
  showErrorMock: vi.fn(),
  showSuccessMock: vi.fn(),
  showInfoMock: vi.fn()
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

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: updateAccountMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      fetchUpstreamModels: fetchUpstreamModelsMock,
      syncUpstreamModels: syncUpstreamModelsMock,
      listUpstreamMultiplierChanges: vi.fn().mockResolvedValue([])
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn()
}))

import EditAccountModal from '../EditAccountModal.vue'
import { addMonthsToTimestamp } from '@/utils/format'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

function buildAntigravityAccount(id = 3, modelMapping: Record<string, string> = {}) {
  return {
    id,
    name: `Antigravity ${id}`,
    notes: '',
    platform: 'antigravity',
    type: 'oauth',
    credentials: {
      antigravity_project_id: 'proj-1',
      model_mapping: modelMapping
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function buildAnthropicApiKeyAccount(id = 21, modelMapping: Record<string, string> = {}) {
  return {
    id,
    name: `Anthropic ${id}`,
    notes: '',
    platform: 'anthropic',
    type: 'apikey',
    credentials: {
      api_key: 'sk-ant-test',
      model_mapping: modelMapping
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function mountModal(account: any, locale: 'en' | 'zh' = 'zh') {
  return mount(EditAccountModal, {
    props: { show: true, account, proxies: [], groups: [] },
    global: {
      plugins: [createI18n({ legacy: false, locale, fallbackLocale: 'en', messages: { en, zh } })],
      stubs: {
        BaseDialog: BaseDialogStub,
        Icon: true,
        Select: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        ConfirmDialog: true,
        AccountUpstreamMultiplierHistory: true,
        UpstreamMultiplierModal: true,
        WebSearchEmulationField: true,
        CNQuotaFields: true,
        OllamaCloudSessionField: true
      }
    }
  })
}

describe('EditAccountModal V09-T53 feedback (AC132, AC133, AC135)', () => {
  beforeEach(() => {
    updateAccountMock.mockReset()
    fetchUpstreamModelsMock.mockReset()
    fetchUpstreamModelsMock.mockResolvedValue([])
    syncUpstreamModelsMock.mockReset()
    showErrorMock.mockReset()
    showSuccessMock.mockReset()
    showInfoMock.mockReset()
  })

  afterEach(() => {
    vi.useRealTimers()
  })

  it('AC132: blocks submit on duplicate/conflicting Antigravity mappings and shows backend MODEL_MAPPING_CONFLICT reason', async () => {
    const wrapper = mountModal(
      buildAntigravityAccount(3, {
        'claude-opus-4-6': 'claude-opus-4-6',
        'claude-*': 'claude-sonnet-4-6'
      })
    )
    await flushPromises()

    expect(wrapper.get('[data-testid="edit-antigravity-model-mapping-error"]').text()).toContain(
      '白名单精确模型与通配符映射规则存在冲突'
    )

    await (wrapper.vm as any).handleSubmit()
    await flushPromises()
    expect(updateAccountMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalled()

    // Fix local conflict, then simulate backend returning MODEL_MAPPING_CONFLICT envelope
    await wrapper.setProps({
      account: buildAntigravityAccount(3, { 'claude-opus-4-6': 'claude-opus-4-6-thinking' })
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="edit-antigravity-model-mapping-error"]').exists()).toBe(false)

    updateAccountMock.mockRejectedValueOnce({
      status: 400,
      reason: 'MODEL_MAPPING_CONFLICT',
      metadata: { field: 'credentials.model_mapping', violation: 'duplicate_source' }
    })

    await (wrapper.vm as any).handleSubmit()
    await flushPromises()

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(showErrorMock).toHaveBeenLastCalledWith(
      '模型映射存在冲突（credentials.model_mapping）：存在重复的源模型规则'
    )
    expect(wrapper.emitted('close')).toBeUndefined()
    wrapper.unmount()
  })

  it('AC133: shows safe backend sync error, supports retry, and drops stale sync response after account switch', async () => {
    let resolveStale!: (value: { models: string[] }) => void
    syncUpstreamModelsMock
      .mockReturnValueOnce(new Promise(resolve => { resolveStale = resolve }))
      .mockRejectedValueOnce({ status: 502, message: 'Upstream returned 503' })
      .mockResolvedValueOnce({ models: ['gemini-3.8-flash'] })

    const wrapper = mountModal(buildAntigravityAccount(11, {}))
    await flushPromises()

    const findSyncBtn = () =>
      wrapper.findAll('button').find(b => b.text().includes('同步上游'))!

    // Start sync for account 11, then switch to account 12 before it resolves
    await findSyncBtn().trigger('click')
    await wrapper.setProps({ account: buildAntigravityAccount(12, {}) })
    await flushPromises()

    resolveStale({ models: ['stale-model-from-11'] })
    await flushPromises()
    expect((wrapper.vm as any).antigravityModelMappings).toEqual([])
    expect(showSuccessMock).not.toHaveBeenCalled()

    // Trigger sync on account 12 -> fails with plain API error object
    await findSyncBtn().trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="antigravity-upstream-sync-error"]').text()).toContain(
      'Upstream returned 503'
    )
    expect(showErrorMock).toHaveBeenCalledWith(expect.stringContaining('Upstream returned 503'))

    // Retry on account 12 -> succeeds and clears error
    await findSyncBtn().trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="antigravity-upstream-sync-error"]').exists()).toBe(false)
    expect((wrapper.vm as any).antigravityModelMappings).toEqual([
      { from: 'gemini-3.8-flash', to: 'gemini-3.8-flash' }
    ])
    wrapper.unmount()
  })

  it('AC135: expiry month/year preset buttons update expires_at and clear resets it', async () => {
    vi.useFakeTimers()
    const fixedNow = new Date(2026, 0, 31, 12, 30, 0)
    vi.setSystemTime(fixedNow)

    const wrapper = mountModal(buildAntigravityAccount(3, {}))
    await flushPromises()

    await wrapper.get('[data-testid="expires-preset-1m"]').trigger('click')
    expect((wrapper.vm as any).form.expires_at).toBe(addMonthsToTimestamp(1, fixedNow))

    await wrapper.get('[data-testid="expires-preset-12m"]').trigger('click')
    expect((wrapper.vm as any).form.expires_at).toBe(addMonthsToTimestamp(12, fixedNow))

    await wrapper.get('[data-testid="expires-preset-clear"]').trigger('click')
    expect((wrapper.vm as any).form.expires_at).toBeNull()
    wrapper.unmount()
  })

  it('drops stale generic upstream model fetch responses after account switch, close, and unmount', async () => {
    let resolveStale!: (value: Array<{ id: string }>) => void
    let rejectSecond!: (reason?: unknown) => void
    let resolveOnClose!: (value: Array<{ id: string }>) => void
    let rejectOnUnmount!: (reason?: unknown) => void

    fetchUpstreamModelsMock
      .mockReturnValueOnce(new Promise((resolve) => { resolveStale = resolve }))
      .mockReturnValueOnce(new Promise((_resolve, reject) => { rejectSecond = reject }))
      .mockReturnValueOnce(new Promise((resolve) => { resolveOnClose = resolve }))
      .mockReturnValueOnce(new Promise((_resolve, reject) => { rejectOnUnmount = reject }))

    const wrapper = mountModal(buildAnthropicApiKeyAccount(21, { 'claude-old': 'claude-new' }))
    await flushPromises()

    const findFetchBtn = () =>
      wrapper.findAll('button').find(b => b.text().includes('获取上游支持模型'))!
    expect(findFetchBtn()).toBeTruthy()

    // Start generic fetch for account 21, then switch to account 22 before it resolves
    await findFetchBtn().trigger('click')
    expect((wrapper.vm as any).fetchingUpstreamModels).toBe(true)

    await wrapper.setProps({ account: buildAnthropicApiKeyAccount(22, {}) })
    await flushPromises()
    expect((wrapper.vm as any).fetchingUpstreamModels).toBe(false)

    // Start a second fetch on account 22; stale response from account 21 must not mutate state or clear loading
    const secondFetch = (wrapper.vm as any).fetchUpstreamSupportedModels()
    await flushPromises()
    expect((wrapper.vm as any).fetchingUpstreamModels).toBe(true)

    resolveStale([{ id: 'stale-model-from-21' }])
    await flushPromises()
    expect((wrapper.vm as any).modelMappings).toEqual([])
    expect((wrapper.vm as any).fetchingUpstreamModels).toBe(true)
    expect(showSuccessMock).not.toHaveBeenCalled()

    // Current request on account 22 fails with plain API error object -> extractApiErrorMessage extracts error field
    rejectSecond({ status: 502, error: 'Upstream catalog unavailable' })
    await secondFetch
    await flushPromises()
    expect((wrapper.vm as any).fetchingUpstreamModels).toBe(false)
    expect(showErrorMock).toHaveBeenLastCalledWith('Upstream catalog unavailable')

    // Start fetch on account 22, then close modal before it resolves
    showErrorMock.mockClear()
    const closeFetch = (wrapper.vm as any).fetchUpstreamSupportedModels()
    await flushPromises()
    expect((wrapper.vm as any).fetchingUpstreamModels).toBe(true)

    await wrapper.setProps({ show: false })
    await flushPromises()
    expect((wrapper.vm as any).fetchingUpstreamModels).toBe(false)

    resolveOnClose([{ id: 'stale-model-after-close' }])
    await closeFetch
    await flushPromises()
    expect((wrapper.vm as any).modelMappings).toEqual([])
    expect(showSuccessMock).not.toHaveBeenCalled()
    expect(showErrorMock).not.toHaveBeenCalled()

    // Reopen on account 23, start fetch, then unmount before rejection settles
    await wrapper.setProps({ show: true, account: buildAnthropicApiKeyAccount(23, {}) })
    await flushPromises()
    const unmountFetch = (wrapper.vm as any).fetchUpstreamSupportedModels()
    await flushPromises()
    wrapper.unmount()

    rejectOnUnmount({ status: 500, message: 'Stale error after unmount' })
    await unmountFetch
    await flushPromises()
    expect(showErrorMock).not.toHaveBeenCalled()
  })

  it('rejects invalid expiry datetime visibly and blocks submission instead of clearing expires_at', async () => {
    const initialExpiresAt = Math.floor(new Date(2026, 5, 1, 12, 0).getTime() / 1000)
    const account = { ...buildAntigravityAccount(30), expires_at: initialExpiresAt }
    const wrapper = mountModal(account, 'en')
    await flushPromises()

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
    expect(updateAccountMock).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="expires-preset-clear"]').trigger('click')
    await flushPromises()
    expect((wrapper.vm as any).expiresAtInvalid).toBe(false)
    expect((wrapper.vm as any).form.expires_at).toBeNull()
    expect(wrapper.find('[data-testid="expires-at-error"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('preserves expires_at and blocks submit on native badInput with empty DOM value', async () => {
    const initialExpiresAt = Math.floor(new Date(2026, 5, 1, 12, 0).getTime() / 1000)
    const account = { ...buildAntigravityAccount(31), expires_at: initialExpiresAt }
    const wrapper = mountModal(account, 'en')
    await flushPromises()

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
    expect(updateAccountMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
