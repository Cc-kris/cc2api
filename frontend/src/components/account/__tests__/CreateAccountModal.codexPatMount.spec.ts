import { describe, expect, it, vi, beforeEach } from 'vitest'
import { defineComponent } from 'vue'
import { mount, flushPromises } from '@vue/test-utils'

// Synthetic fixture only. This token is not a real credential.
const SYNTHETIC_PAT = 'at-synthetic-fixture-token-0000'

const { createPATMock, showError, showSuccess } = vi.hoisted(() => ({
  createPATMock: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn()
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess, showInfo: vi.fn(), showWarning: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: vi.fn(),
      createOpenAICodexPAT: createPATMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false })
    },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }), getSettings: vi.fn().mockResolvedValue({}) },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
  }
}))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn() }))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key })
}))

import CreateAccountModal from '../CreateAccountModal.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

// Mirrors the rejection shape from src/api/client.ts: {status, code, reason, error, message, metadata}.
const normalized = (status: number, fields: { reason?: string; error?: string; message?: string } = {}) => ({
  status,
  code: status,
  reason: fields.reason ?? '',
  error: fields.error,
  message: fields.message ?? '',
  metadata: {}
})

const FlowStub = defineComponent({
  name: 'OAuthAuthorizationFlow',
  emits: ['import-codex-pat'],
  methods: { reset: vi.fn() },
  template: '<div data-testid="oauth-flow-stub" />'
})

const BaseDialog = defineComponent({ props: ['show'], template: '<div v-if="show"><slot/><slot name="footer"/></div>' })

function mountModal() {
  return mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: {
      stubs: {
        BaseDialog,
        Icon: true,
        PlatformIcon: true,
        Select: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        ProxyAdBanner: true,
        OAuthAuthorizationFlow: FlowStub
      }
    }
  })
}

async function mountOpenAIOAuth() {
  const wrapper = mountModal()
  const vm = wrapper.vm as any
  vm.form.platform = 'openai'
  vm.accountCategory = 'oauth-based'
  vm.step = 2
  await flushPromises()
  const flow = wrapper.findComponent(FlowStub)
  expect(flow.exists()).toBe(true)
  return { wrapper, flow }
}

describe('CreateAccountModal Codex PAT mounted behavior', () => {
  beforeEach(() => {
    createPATMock.mockReset()
    showError.mockReset()
    showSuccess.mockReset()
  })

  it('passes the PAT option to the flow only for OpenAI and submits the trimmed token through the typed API', async () => {
    createPATMock.mockResolvedValueOnce({ id: 11, name: 'pat', platform: 'openai', type: 'oauth' })
    const { wrapper, flow } = await mountOpenAIOAuth()
    expect(flow.exists()).toBe(true)

    flow.vm.$emit('import-codex-pat', `  ${SYNTHETIC_PAT}  `)
    await flushPromises()

    expect(createPATMock).toHaveBeenCalledTimes(1)
    const payload = createPATMock.mock.calls[0][0]
    expect(payload.access_token).toBe(SYNTHETIC_PAT)
    expect(payload).not.toHaveProperty('confirm_mixed_channel_risk')
    expect(showSuccess).toHaveBeenCalledWith('admin.accounts.accountCreated')
    expect(wrapper.emitted('created')).toBeTruthy()
    wrapper.unmount()
  })

  it('shows only the fixed localized message and never the raw backend detail', async () => {
    const leakedDetail = 'backend echoed at-leaked-value-123'
    createPATMock.mockRejectedValueOnce(normalized(400, { message: leakedDetail }))
    const { wrapper, flow } = await mountOpenAIOAuth()

    flow.vm.$emit('import-codex-pat', SYNTHETIC_PAT)
    await flushPromises()

    expect(showError).toHaveBeenCalledWith('admin.accounts.oauth.openai.codexPatImportFailed')
    const allShown = JSON.stringify(showError.mock.calls) + JSON.stringify(wrapper.emitted())
    expect(allShown).not.toContain(leakedDetail)
    expect(allShown).not.toContain('at-leaked-value-123')
    expect(wrapper.emitted('created')).toBeFalsy()
    wrapper.unmount()
  })

  it('opens the mixed-channel dialog on the structured 409 and resubmits with the risk flag only after confirmation', async () => {
    createPATMock
      .mockRejectedValueOnce(normalized(409, { reason: 'mixed_channel_warning', message: 'raw server text' }))
      .mockResolvedValueOnce({ id: 12, name: 'pat', platform: 'openai', type: 'oauth' })
    const { wrapper, flow } = await mountOpenAIOAuth()

    flow.vm.$emit('import-codex-pat', SYNTHETIC_PAT)
    await flushPromises()

    const vm = wrapper.vm as any
    expect(createPATMock).toHaveBeenCalledTimes(1)
    expect(createPATMock.mock.calls[0][0]).not.toHaveProperty('confirm_mixed_channel_risk')
    expect(vm.showMixedChannelWarning).toBe(true)
    expect(vm.mixedChannelWarningRawMessage).toBe('admin.accounts.oauth.openai.codexPatMixedChannelConfirm')
    expect(vm.mixedChannelWarningRawMessage).not.toContain('raw server text')
    expect(showError).not.toHaveBeenCalled()

    await vm.handleMixedChannelConfirm()
    await flushPromises()

    expect(createPATMock).toHaveBeenCalledTimes(2)
    expect(createPATMock.mock.calls[1][0]).toMatchObject({ access_token: SYNTHETIC_PAT, confirm_mixed_channel_risk: true })
    expect(showSuccess).toHaveBeenCalledWith('admin.accounts.accountCreated')
    wrapper.unmount()
  })

  it('does not resubmit when the mixed-channel dialog is cancelled', async () => {
    createPATMock.mockRejectedValueOnce(normalized(409, { reason: 'mixed_channel_warning' }))
    const { wrapper, flow } = await mountOpenAIOAuth()

    flow.vm.$emit('import-codex-pat', SYNTHETIC_PAT)
    await flushPromises()

    const vm = wrapper.vm as any
    expect(vm.showMixedChannelWarning).toBe(true)
    vm.handleMixedChannelCancel()
    await flushPromises()
    expect(createPATMock).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('treats an unknown 409 reason as a plain failure with the fixed message', async () => {
    createPATMock.mockRejectedValueOnce(normalized(409, { reason: 'other_conflict', message: 'raw conflict text' }))
    const { wrapper, flow } = await mountOpenAIOAuth()

    flow.vm.$emit('import-codex-pat', SYNTHETIC_PAT)
    await flushPromises()

    expect((wrapper.vm as any).showMixedChannelWarning).toBe(false)
    expect(showError).toHaveBeenCalledWith('admin.accounts.oauth.openai.codexPatImportFailed')
    expect(JSON.stringify(showError.mock.calls)).not.toContain('raw conflict text')
    wrapper.unmount()
  })

  it('accepts the known conflict from the top-level error field as well as reason', async () => {
    createPATMock
      .mockRejectedValueOnce(normalized(409, { error: 'mixed_channel_warning', message: 'raw' }))
      .mockResolvedValueOnce({ id: 13, name: 'pat', platform: 'openai', type: 'oauth' })
    const { wrapper, flow } = await mountOpenAIOAuth()

    flow.vm.$emit('import-codex-pat', SYNTHETIC_PAT)
    await flushPromises()
    expect((wrapper.vm as any).showMixedChannelWarning).toBe(true)
    await (wrapper.vm as any).handleMixedChannelConfirm()
    await flushPromises()
    expect(createPATMock).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('does not reopen the mixed-channel dialog after the user already confirmed', async () => {
    createPATMock
      .mockRejectedValueOnce(normalized(409, { reason: 'mixed_channel_warning' }))
      .mockRejectedValueOnce(normalized(409, { reason: 'mixed_channel_warning', message: 'raw again' }))
    const { wrapper, flow } = await mountOpenAIOAuth()

    flow.vm.$emit('import-codex-pat', SYNTHETIC_PAT)
    await flushPromises()
    await (wrapper.vm as any).handleMixedChannelConfirm()
    await flushPromises()

    expect(createPATMock).toHaveBeenCalledTimes(2)
    expect(createPATMock.mock.calls[1][0]).toMatchObject({ confirm_mixed_channel_risk: true })
    expect((wrapper.vm as any).showMixedChannelWarning).toBe(false)
    expect(showError).toHaveBeenCalledWith('admin.accounts.oauth.openai.codexPatImportFailed')
    expect(JSON.stringify(showError.mock.calls)).not.toContain('raw again')
    wrapper.unmount()
  })

  it('rejects an empty PAT locally without calling the API', async () => {
    const { wrapper, flow } = await mountOpenAIOAuth()

    flow.vm.$emit('import-codex-pat', '   ')
    await flushPromises()

    expect(createPATMock).not.toHaveBeenCalled()
    expect((wrapper.vm as any).openaiOAuth.error.value).toBe('admin.accounts.oauth.openai.codexPatEmpty')
    wrapper.unmount()
  })
})

describe('Codex PAT locale labels', () => {
  const keys = [
    'codexPatAuth',
    'codexPatDesc',
    'codexPatInputLabel',
    'codexPatPlaceholder',
    'codexPatHint',
    'codexPatImportAndCreate',
    'codexPatEmpty',
    'codexPatImportFailed',
    'codexPatMixedChannelConfirm'
  ]

  it.each([
    ['en', en],
    ['zh', zh]
  ])('%s defines every PAT label used by the flow and modal', (_name, locale: any) => {
    const block = locale.admin.accounts.oauth.openai
    for (const key of keys) {
      expect(typeof block[key]).toBe('string')
      expect(block[key].length).toBeGreaterThan(0)
    }
  })
})
