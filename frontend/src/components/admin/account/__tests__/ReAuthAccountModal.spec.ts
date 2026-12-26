import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ref } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'

const {
  applyOAuthCredentialsMock,
  updateMock,
  clearErrorMock,
  exchangeCodeMock,
  showSuccessMock,
  showErrorMock,
  openaiExchangeAuthCodeMock,
  openaiValidateRefreshTokenMock,
  geminiExchangeAuthCodeMock,
  antigravityExchangeAuthCodeMock,
  claudeOAuthState,
  openaiOAuthState,
  geminiOAuthState,
  antigravityOAuthState,
  grokOAuthState
} = vi.hoisted(() => ({
  applyOAuthCredentialsMock: vi.fn(),
  updateMock: vi.fn(),
  clearErrorMock: vi.fn(),
  exchangeCodeMock: vi.fn(),
  showSuccessMock: vi.fn(),
  showErrorMock: vi.fn(),
  openaiExchangeAuthCodeMock: vi.fn(),
  openaiValidateRefreshTokenMock: vi.fn(),
  geminiExchangeAuthCodeMock: vi.fn(),
  antigravityExchangeAuthCodeMock: vi.fn(),
  claudeOAuthState: {
    authUrl: null as any,
    sessionId: null as any,
    loading: null as any,
    error: null as any
  },
  openaiOAuthState: {
    authUrl: null as any,
    sessionId: null as any,
    oauthState: null as any,
    loading: null as any,
    error: null as any
  },
  geminiOAuthState: {
    authUrl: null as any,
    sessionId: null as any,
    state: null as any,
    loading: null as any,
    error: null as any
  },
  antigravityOAuthState: {
    authUrl: null as any,
    sessionId: null as any,
    state: null as any,
    loading: null as any,
    error: null as any
  },
  grokOAuthState: {
    authUrl: null as any,
    sessionId: null as any,
    state: null as any,
    loading: null as any,
    error: null as any
  }
}))

claudeOAuthState.authUrl = ref('')
claudeOAuthState.sessionId = ref('')
claudeOAuthState.loading = ref(false)
claudeOAuthState.error = ref('')

openaiOAuthState.authUrl = ref('')
openaiOAuthState.sessionId = ref('')
openaiOAuthState.oauthState = ref('')
openaiOAuthState.loading = ref(false)
openaiOAuthState.error = ref('')

geminiOAuthState.authUrl = ref('')
geminiOAuthState.sessionId = ref('')
geminiOAuthState.state = ref('')
geminiOAuthState.loading = ref(false)
geminiOAuthState.error = ref('')

antigravityOAuthState.authUrl = ref('')
antigravityOAuthState.sessionId = ref('')
antigravityOAuthState.state = ref('')
antigravityOAuthState.loading = ref(false)
antigravityOAuthState.error = ref('')

grokOAuthState.authUrl = ref('')
grokOAuthState.sessionId = ref('')
grokOAuthState.state = ref('')
grokOAuthState.loading = ref(false)
grokOAuthState.error = ref('')

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showError: showErrorMock
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      applyOAuthCredentials: applyOAuthCredentialsMock,
      update: updateMock,
      clearError: clearErrorMock,
      exchangeCode: exchangeCodeMock
    }
  }
}))

vi.mock('@/composables/useAccountOAuth', () => ({
  useAccountOAuth: () => ({
    ...claudeOAuthState,
    resetState: () => {
      claudeOAuthState.authUrl.value = ''
      claudeOAuthState.sessionId.value = ''
      claudeOAuthState.loading.value = false
      claudeOAuthState.error.value = ''
    },
    generateAuthUrl: vi.fn(),
    buildExtraInfo: (tokenInfo: Record<string, string>) => {
      const extra: Record<string, string> = {}
      if (tokenInfo.org_uuid) extra.org_uuid = tokenInfo.org_uuid
      if (tokenInfo.email_address) extra.email_address = tokenInfo.email_address
      return Object.keys(extra).length > 0 ? extra : undefined
    }
  })
}))

vi.mock('@/composables/useOpenAIOAuth', () => ({
  useOpenAIOAuth: () => ({
    ...openaiOAuthState,
    resetState: () => {
      openaiOAuthState.authUrl.value = ''
      openaiOAuthState.sessionId.value = ''
      openaiOAuthState.oauthState.value = ''
      openaiOAuthState.loading.value = false
      openaiOAuthState.error.value = ''
    },
    generateAuthUrl: vi.fn(),
    exchangeAuthCode: openaiExchangeAuthCodeMock,
    validateRefreshToken: openaiValidateRefreshTokenMock,
    buildCredentials: (info: Record<string, unknown>) => ({
      access_token: info.access_token,
      ...(info.refresh_token ? { refresh_token: info.refresh_token } : {}),
      ...(info.expires_at ? { expires_at: info.expires_at } : {})
    }),
    buildExtraInfo: (info: Record<string, unknown>) =>
      info.email ? { email: String(info.email) } : undefined
  })
}))

vi.mock('@/composables/useGeminiOAuth', () => ({
  useGeminiOAuth: () => ({
    ...geminiOAuthState,
    resetState: () => {
      geminiOAuthState.authUrl.value = ''
      geminiOAuthState.sessionId.value = ''
      geminiOAuthState.state.value = ''
      geminiOAuthState.loading.value = false
      geminiOAuthState.error.value = ''
    },
    generateAuthUrl: vi.fn(),
    exchangeAuthCode: geminiExchangeAuthCodeMock,
    buildCredentials: (info: Record<string, unknown>) => ({ access_token: info.access_token })
  })
}))

vi.mock('@/composables/useAntigravityOAuth', () => ({
  useAntigravityOAuth: () => ({
    ...antigravityOAuthState,
    resetState: () => {
      antigravityOAuthState.authUrl.value = ''
      antigravityOAuthState.sessionId.value = ''
      antigravityOAuthState.state.value = ''
      antigravityOAuthState.loading.value = false
      antigravityOAuthState.error.value = ''
    },
    generateAuthUrl: vi.fn(),
    exchangeAuthCode: antigravityExchangeAuthCodeMock,
    buildCredentials: (info: Record<string, unknown>) => ({ access_token: info.access_token })
  })
}))

vi.mock('@/composables/useGrokOAuth', () => ({
  useGrokOAuth: () => ({
    ...grokOAuthState,
    resetState: () => {
      grokOAuthState.authUrl.value = ''
      grokOAuthState.sessionId.value = ''
      grokOAuthState.state.value = ''
      grokOAuthState.loading.value = false
      grokOAuthState.error.value = ''
    },
    generateAuthUrl: vi.fn(),
    exchangeAuthCode: vi.fn(),
    buildCredentials: (info: Record<string, unknown>) => ({ access_token: info.access_token }),
    buildExtraInfo: () => ({})
  })
}))

const {
  oauthFlowStubExposed
} = vi.hoisted(() => ({
  oauthFlowStubExposed: {
    authCode: 'auth-code-123',
    oauthState: 'state-123',
    projectId: '',
    sessionKey: 'sk-ant-sid01-test',
    inputMethod: 'manual',
    reset: vi.fn()
  }
}))

vi.mock('@/components/account/OAuthAuthorizationFlow.vue', async () => {
  const { defineComponent: defineStubComponent, toRefs } = await import('vue')
  return {
    default: defineStubComponent({
      name: 'OAuthAuthorizationFlow',
      props: [
        'addMethod',
        'authUrl',
        'sessionId',
        'loading',
        'error',
        'showCookieOption',
        'showRefreshTokenOption',
        'refreshTokenDesc',
        'refreshTokenActionLabel',
        'platform'
      ],
      emits: ['generate-url', 'cookie-auth', 'validate-refresh-token'],
      setup(_props, { expose }) {
        expose({ ...toRefs(oauthFlowStubExposed), reset: oauthFlowStubExposed.reset })
        return {}
      },
      template: `
        <div
          data-testid="oauth-flow-stub"
          :data-show-rt="String(Boolean(showRefreshTokenOption))"
          :data-add-method="addMethod"
        >
          <button data-testid="emit-generate" @click="$emit('generate-url')" />
          <button data-testid="emit-rt" @click="$emit('validate-refresh-token', 'rt-synthetic-123')" />
          <button data-testid="emit-cookie" @click="$emit('cookie-auth', 'sk-ant-sid01-test')" />
          <span data-testid="oauth-error">{{ error }}</span>
        </div>
      `
    })
  }
})

import ReAuthAccountModal from '../ReAuthAccountModal.vue'

function mountModal(account: Account, show = true) {
  return mount(ReAuthAccountModal, {
    props: { show, account },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Icon: true
      }
    }
  })
}

describe('ReAuthAccountModal', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    claudeOAuthState.sessionId.value = 'sess-claude'
    claudeOAuthState.error.value = ''
    claudeOAuthState.loading.value = false
    openaiOAuthState.sessionId.value = 'sess-openai'
    openaiOAuthState.oauthState.value = 'state-123'
    openaiOAuthState.error.value = ''
    openaiOAuthState.loading.value = false
    geminiOAuthState.sessionId.value = 'sess-gemini'
    geminiOAuthState.state.value = 'state-123'
    geminiOAuthState.error.value = ''
    antigravityOAuthState.sessionId.value = 'sess-ag'
    antigravityOAuthState.state.value = 'state-123'
    antigravityOAuthState.error.value = ''
    oauthFlowStubExposed.authCode = 'auth-code-123'
    oauthFlowStubExposed.oauthState = 'state-123'
    oauthFlowStubExposed.inputMethod = 'manual'
  })

  it('renders the Grok zinc account header without changing the OpenAI green header', async () => {
    const account = { id: 1, name: 'Test account', type: 'oauth', platform: 'grok' } as Account
    const wrapper = mountModal(account)
    const gradientClasses = () =>
      wrapper
        .get('.bg-gradient-to-br')
        .classes()
        .filter((name) => name.startsWith('from-') || name.startsWith('to-'))

    try {
      expect(gradientClasses()).toEqual(['from-zinc-500', 'to-zinc-700'])
      expect(wrapper.text()).toContain('admin.accounts.oauth.grok.accountLabel')

      await wrapper.setProps({ account: { ...account, platform: 'openai' } })
      expect(gradientClasses()).toEqual(['from-green-500', 'to-green-600'])
      expect(wrapper.text()).toContain('admin.accounts.openaiAccount')
    } finally {
      wrapper.unmount()
    }
  })

  it('re-authorizes OpenAI user OAuth via refresh token using applyOAuthCredentials (AC129/AC203)', async () => {
    const account = {
      id: 7,
      name: 'OpenAI User OAuth',
      type: 'oauth',
      platform: 'openai',
      proxy_id: 3,
      credentials: { client_id: 'custom-client' }
    } as Account
    const updated = { ...account, status: 'active' }
    openaiValidateRefreshTokenMock.mockResolvedValueOnce({
      access_token: 'new-access',
      refresh_token: 'new-refresh',
      expires_at: 1900000000,
      email: 'user@example.com'
    })
    applyOAuthCredentialsMock.mockResolvedValueOnce(updated)

    const wrapper = mountModal(account)
    try {
      expect(wrapper.get('[data-testid="oauth-flow-stub"]').attributes('data-show-rt')).toBe('true')
      await wrapper.get('[data-testid="emit-rt"]').trigger('click')
      await flushPromises()

      expect(openaiValidateRefreshTokenMock).toHaveBeenCalledWith('rt-synthetic-123', 3, 'custom-client')
      expect(applyOAuthCredentialsMock).toHaveBeenCalledWith(7, {
        credentials: {
          access_token: 'new-access',
          refresh_token: 'new-refresh',
          expires_at: 1900000000
        },
        extra: { email: 'user@example.com' }
      })
      expect(updateMock).not.toHaveBeenCalled()
      expect(clearErrorMock).not.toHaveBeenCalled()
      expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
      expect(wrapper.emitted('close')).toHaveLength(1)
    } finally {
      wrapper.unmount()
    }
  })

  it('does not call applyOAuthCredentials when OpenAI RT exchange fails or returns empty access_token', async () => {
    const account = { id: 8, name: 'OpenAI', type: 'oauth', platform: 'openai' } as Account
    openaiValidateRefreshTokenMock.mockResolvedValueOnce(null)
    const wrapper = mountModal(account)
    try {
      await wrapper.get('[data-testid="emit-rt"]').trigger('click')
      await flushPromises()
      expect(applyOAuthCredentialsMock).not.toHaveBeenCalled()
      expect(wrapper.emitted('close')).toBeUndefined()

      openaiValidateRefreshTokenMock.mockResolvedValueOnce({ access_token: '   ', refresh_token: 'rt' })
      await wrapper.get('[data-testid="emit-rt"]').trigger('click')
      await flushPromises()
      expect(applyOAuthCredentialsMock).not.toHaveBeenCalled()
      expect(openaiOAuthState.error.value).toBe('admin.accounts.oauth.applyErrors.OAUTH_ACCESS_TOKEN_REQUIRED')
      expect(wrapper.emitted('reauthorized')).toBeUndefined()
      expect(wrapper.emitted('close')).toBeUndefined()
    } finally {
      wrapper.unmount()
    }
  })

  it.each([
    [409, 'OAUTH_CREDENTIALS_CHANGED'],
    [503, 'OAUTH_CACHE_INVALIDATION_FAILED']
  ])('keeps modal open and surfaces error when applyOAuthCredentials returns %s %s', async (status, reason) => {
    const account = { id: 9, name: 'OpenAI', type: 'oauth', platform: 'openai' } as Account
    openaiValidateRefreshTokenMock.mockResolvedValueOnce({
      access_token: 'new-access',
      refresh_token: 'new-refresh'
    })
    applyOAuthCredentialsMock.mockRejectedValueOnce({ status, code: status, reason, message: 'failed' })

    const wrapper = mountModal(account)
    try {
      await wrapper.get('[data-testid="emit-rt"]').trigger('click')
      await flushPromises()

      expect(showErrorMock).toHaveBeenCalled()
      expect(wrapper.emitted('reauthorized')).toBeUndefined()
      expect(wrapper.emitted('close')).toBeUndefined()
    } finally {
      wrapper.unmount()
    }
  })

  it('hides RT option and refuses update/applyOAuthCredentials for OpenAI PAT and Agent Identity', async () => {
    for (const creds of [{ auth_mode: 'personalAccessToken' }, { auth_mode: 'agentIdentity' }]) {
      openaiOAuthState.error.value = ''
      const account = { id: 10, name: 'Special OpenAI', type: 'oauth', platform: 'openai', credentials: creds } as Account
      const wrapper = mountModal(account)
      try {
        await flushPromises()
        expect(wrapper.get('[data-testid="oauth-flow-stub"]').attributes('data-show-rt')).toBe('false')
        await wrapper.find('button.btn-primary').trigger('click')
        await flushPromises()
        expect(openaiOAuthState.error.value).toBe('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')
        expect(openaiExchangeAuthCodeMock).not.toHaveBeenCalled()
        expect(applyOAuthCredentialsMock).not.toHaveBeenCalled()
        expect(updateMock).not.toHaveBeenCalled()
        expect(wrapper.emitted('close')).toBeUndefined()
      } finally {
        wrapper.unmount()
      }
    }
  })

  it('uses applyOAuthCredentials for OpenAI user OAuth code exchange', async () => {
    const account = { id: 12, name: 'OpenAI', type: 'oauth', platform: 'openai' } as Account
    const updated = { ...account, status: 'active' }
    openaiExchangeAuthCodeMock.mockResolvedValueOnce({ access_token: 'at-code', refresh_token: 'rt-code' })
    applyOAuthCredentialsMock.mockResolvedValueOnce(updated)

    const wrapper = mountModal(account)
    try {
      await flushPromises()
      await wrapper.find('button.btn-primary').trigger('click')
      await flushPromises()
      expect(applyOAuthCredentialsMock).toHaveBeenCalledWith(12, {
        credentials: { access_token: 'at-code', refresh_token: 'rt-code' }
      })
      expect(updateMock).not.toHaveBeenCalled()
      expect(clearErrorMock).not.toHaveBeenCalled()
      expect(wrapper.emitted('reauthorized')).toEqual([[updated]])
    } finally {
      wrapper.unmount()
    }
  })

  it.each(['oauth', 'setup-token'] as const)(
    'locks Anthropic %s re-auth to its current type and uses applyOAuthCredentials',
    async (type) => {
      const account = { id: 20, name: 'Claude', type, platform: 'anthropic' } as Account
      const updated = { ...account, status: 'active' }
      exchangeCodeMock.mockResolvedValue({ access_token: 'claude-at', org_uuid: 'org-1', email_address: 'a@b.com' })
      applyOAuthCredentialsMock.mockResolvedValue(updated)

      const wrapper = mountModal(account, true)
      try {
        await flushPromises()
        expect(wrapper.findAll('input[type="radio"]')).toHaveLength(0)
        const lockedDisplay = wrapper.get('[data-testid="anthropic-auth-method-locked"]').text()
        const expectedLabel =
          type === 'oauth' ? 'admin.accounts.types.oauth' : 'admin.accounts.setupTokenLongLived'
        const forbiddenLabel =
          type === 'oauth' ? 'admin.accounts.setupTokenLongLived' : 'admin.accounts.types.oauth'
        expect(lockedDisplay).toContain(expectedLabel)
        expect(lockedDisplay).not.toContain(forbiddenLabel)
        expect(wrapper.get('[data-testid="oauth-flow-stub"]').attributes('data-add-method')).toBe(type)

        await wrapper.find('button.btn-primary').trigger('click')
        await flushPromises()
        expect(exchangeCodeMock).toHaveBeenLastCalledWith(
          type === 'oauth' ? '/admin/accounts/exchange-code' : '/admin/accounts/exchange-setup-token-code',
          expect.objectContaining({ code: 'auth-code-123' })
        )
        expect(applyOAuthCredentialsMock).toHaveBeenLastCalledWith(20, {
          credentials: { access_token: 'claude-at', org_uuid: 'org-1', email_address: 'a@b.com' },
          extra: { org_uuid: 'org-1', email_address: 'a@b.com' }
        })
        expect(updateMock).not.toHaveBeenCalled()

        await wrapper.get('[data-testid="emit-cookie"]').trigger('click')
        await flushPromises()
        expect(exchangeCodeMock).toHaveBeenLastCalledWith(
          type === 'oauth' ? '/admin/accounts/cookie-auth' : '/admin/accounts/setup-token-cookie-auth',
          expect.objectContaining({ code: 'sk-ant-sid01-test' })
        )
        expect(applyOAuthCredentialsMock).toHaveBeenCalledTimes(2)
        expect(updateMock).not.toHaveBeenCalled()
        expect(clearErrorMock).not.toHaveBeenCalled()
      } finally {
        wrapper.unmount()
      }
    }
  )

  it('refuses Anthropic non-OAuth/setup-token accounts without exchanging or applying credentials', async () => {
    const account = { id: 21, name: 'Claude APIKey', type: 'apikey', platform: 'anthropic' } as Account
    const wrapper = mountModal(account, true)
    try {
      await flushPromises()
      expect(wrapper.find('[data-testid="anthropic-auth-method-locked"]').exists()).toBe(false)
      expect(wrapper.findAll('input[type="radio"]')).toHaveLength(0)

      await wrapper.get('[data-testid="emit-generate"]').trigger('click')
      await flushPromises()
      expect(claudeOAuthState.error.value).toBe('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')

      claudeOAuthState.error.value = ''
      await wrapper.find('button.btn-primary').trigger('click')
      await flushPromises()
      expect(claudeOAuthState.error.value).toBe('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')

      claudeOAuthState.error.value = ''
      await wrapper.get('[data-testid="emit-cookie"]').trigger('click')
      await flushPromises()
      expect(claudeOAuthState.error.value).toBe('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')

      expect(exchangeCodeMock).not.toHaveBeenCalled()
      expect(applyOAuthCredentialsMock).not.toHaveBeenCalled()
      expect(updateMock).not.toHaveBeenCalled()
    } finally {
      wrapper.unmount()
    }
  })

  it('keeps Gemini and Antigravity on the existing update + clearError re-auth path', async () => {
    geminiExchangeAuthCodeMock.mockResolvedValueOnce({ access_token: 'gem-at' })
    antigravityExchangeAuthCodeMock.mockResolvedValueOnce({ access_token: 'ag-at' })
    updateMock.mockResolvedValue({})
    clearErrorMock.mockImplementation(async (id: number) => ({ id, status: 'active' }))

    const gemWrapper = mountModal({ id: 31, name: 'Gemini', type: 'oauth', platform: 'gemini' } as Account)
    try {
      await flushPromises()
      await gemWrapper.find('button.btn-primary').trigger('click')
      await flushPromises()
      expect(updateMock).toHaveBeenCalledWith(31, { type: 'oauth', credentials: { access_token: 'gem-at' } })
      expect(clearErrorMock).toHaveBeenCalledWith(31)
      expect(applyOAuthCredentialsMock).not.toHaveBeenCalled()
    } finally {
      gemWrapper.unmount()
    }

    const agWrapper = mountModal({ id: 32, name: 'Antigravity', type: 'oauth', platform: 'antigravity' } as Account)
    try {
      await flushPromises()
      await agWrapper.find('button.btn-primary').trigger('click')
      await flushPromises()
      expect(updateMock).toHaveBeenCalledWith(32, { type: 'oauth', credentials: { access_token: 'ag-at' } })
      expect(clearErrorMock).toHaveBeenCalledWith(32)
      expect(applyOAuthCredentialsMock).not.toHaveBeenCalled()
    } finally {
      agWrapper.unmount()
    }
  })
})
