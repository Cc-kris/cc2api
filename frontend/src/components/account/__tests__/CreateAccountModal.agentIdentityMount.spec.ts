import { describe, expect, it, vi, beforeEach } from 'vitest'
import { defineComponent } from 'vue'
import { mount, flushPromises } from '@vue/test-utils'

// Synthetic fixture only. This private key is not a real credential.
const SYNTHETIC_AGENT_IDENTITY_JSON = JSON.stringify({
  auth_mode: 'agentIdentity',
  agent_identity: {
    agent_runtime_id: 'runtime-synthetic',
    agent_private_key: 'c3ludGhldGljLXByaXZhdGUta2V5',
    task_id: 'task-synthetic',
    account_id: 'account-synthetic',
    chatgpt_user_id: 'user-synthetic'
  }
})

const { importCodexSessionMock, showError, showSuccess, showWarning } = vi.hoisted(() => ({
  importCodexSessionMock: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
  showWarning: vi.fn()
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess, showWarning, showInfo: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: vi.fn(),
      importCodexSession: importCodexSessionMock,
      createOpenAICodexPAT: vi.fn(),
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

const FlowStub = defineComponent({
  name: 'OAuthAuthorizationFlow',
  props: ['showAgentIdentityOption', 'showCodexSessionImportOption'],
  emits: ['import-codex-session'],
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

async function mountOpenAIOAuth(platform = 'openai') {
  const wrapper = mountModal()
  const vm = wrapper.vm as any
  vm.form.platform = platform
  vm.accountCategory = 'oauth-based'
  vm.step = 2
  await flushPromises()
  const flow = wrapper.findComponent(FlowStub)
  expect(flow.exists()).toBe(true)
  return { wrapper, flow }
}

describe('CreateAccountModal Agent Identity import entry', () => {
  beforeEach(() => {
    importCodexSessionMock.mockReset()
    showError.mockReset()
    showSuccess.mockReset()
    showWarning.mockReset()
  })

  it('exposes the Agent Identity option for OpenAI and submits the auth.json through the import endpoint', async () => {
    importCodexSessionMock.mockResolvedValueOnce({ created: 1, updated: 0, skipped: 0, failed: 0 })
    const { wrapper, flow } = await mountOpenAIOAuth()

    expect(flow.props('showAgentIdentityOption')).toBe(true)
    expect(flow.props('showCodexSessionImportOption')).toBe(true)

    flow.vm.$emit('import-codex-session', SYNTHETIC_AGENT_IDENTITY_JSON)
    await flushPromises()

    expect(importCodexSessionMock).toHaveBeenCalledTimes(1)
    expect(importCodexSessionMock.mock.calls[0][0].content).toBe(SYNTHETIC_AGENT_IDENTITY_JSON)
    expect(showSuccess).toHaveBeenCalled()
    expect(wrapper.emitted('created')).toBeTruthy()
    wrapper.unmount()
  })

  it('does not expose the Agent Identity option for non-OpenAI platforms', async () => {
    const { wrapper, flow } = await mountOpenAIOAuth('anthropic')
    expect(flow.props('showAgentIdentityOption')).toBe(false)
    wrapper.unmount()
  })
})

describe('Agent Identity locale labels', () => {
  const keys = [
    'agentIdentityAuth',
    'agentIdentityDesc',
    'agentIdentityInputLabel',
    'agentIdentityPlaceholder',
    'agentIdentityHint'
  ]

  it.each([
    ['en', en],
    ['zh', zh]
  ])('%s defines every Agent Identity label used by the flow', (_name, locale: any) => {
    const block = locale.admin.accounts.oauth.openai
    for (const key of keys) {
      expect(typeof block[key]).toBe('string')
      expect(block[key].length).toBeGreaterThan(0)
    }
  })
})