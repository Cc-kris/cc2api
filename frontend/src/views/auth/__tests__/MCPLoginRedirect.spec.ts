import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import LoginView from '../LoginView.vue'
import EmailOAuthButtons from '@/components/auth/EmailOAuthButtons.vue'
import LinuxDoOAuthSection from '@/components/auth/LinuxDoOAuthSection.vue'
import OidcOAuthSection from '@/components/auth/OidcOAuthSection.vue'
import DingTalkOAuthSection from '@/components/auth/DingTalkOAuthSection.vue'
import WechatOAuthSection from '@/components/auth/WechatOAuthSection.vue'
import OAuthCallbackView from '../OAuthCallbackView.vue'
import LinuxDoCallbackView from '../LinuxDoCallbackView.vue'
import OidcCallbackView from '../OidcCallbackView.vue'
import DingTalkCallbackView from '../DingTalkCallbackView.vue'
import DingTalkEmailCompletionView from '../DingTalkEmailCompletionView.vue'
import WechatCallbackView from '../WechatCallbackView.vue'

const { route, login, push, replace, exchangeCompletion, apiPost } = vi.hoisted(() => ({
  route: { path: '/login', query: {} as Record<string, unknown>, hash: '' },
  login: vi.fn(), push: vi.fn(), replace: vi.fn(), exchangeCompletion: vi.fn(), apiPost: vi.fn()
}))
vi.mock('vue-router', () => ({ useRoute: () => route, useRouter: () => ({ push, replace, currentRoute: { value: route } }) }))
vi.mock('vue-i18n', () => ({
  createI18n: () => ({ global: { t: (key: string) => key } }),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } })
}))
vi.mock('@/stores', () => ({
  useAuthStore: () => ({
    login, loginWithPasskey: vi.fn(), login2FA: vi.fn(), setToken: vi.fn(),
    setPendingAuthSession: vi.fn(), clearPendingAuthSession: vi.fn(), pendingAuthSession: null
  }),
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showWarning: vi.fn(), cachedPublicSettings: {}, publicSettingsLoaded: true })
}))
vi.mock('@/api/client', () => ({ apiClient: { post: (...args: unknown[]) => apiPost(...args) } }))
vi.mock('@/api/auth', async () => {
  const actual = await vi.importActual<typeof import('@/api/auth')>('@/api/auth')
  return {
    ...actual,
    getPublicSettings: vi.fn().mockResolvedValue({ registration_enabled: false }),
    isTotp2FARequired: () => false,
    resolveWeChatOAuthStart: () => ({ mode: 'open' }),
    exchangePendingOAuthCompletion: exchangeCompletion,
    persistOAuthTokenContext: vi.fn()
  }
})
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))

const authorizationPath = '/oauth/mcp/authorize?' + new URLSearchParams({
  response_type: 'code', client_id: 'desktop', redirect_uri: 'https://client.example.com/callback',
  resource: 'https://api.example.com/api/v1/mcp', state: 'opaque+a&b=c',
  code_challenge: 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM', code_challenge_method: 'S256'
}).toString()
const unencodedAuthorizationPath =
  '/oauth/mcp/authorize?response_type=code&client_id=desktop&redirect_uri=https://client.example.com/callback&resource=https://api.example.com/api/v1/mcp&state=opaque+a&b=c'
const mounted: ReturnType<typeof mount>[] = []
const originalLocation = window.location

beforeEach(() => {
  vi.clearAllMocks()
  route.path = '/login'
  route.hash = ''
  route.query = { redirect: authorizationPath }
  login.mockResolvedValue({})
  Object.defineProperty(window, 'location', {
    configurable: true,
    value: { ...originalLocation, href: 'https://platform.example.com/auth/callback', hash: '' }
  })
})

afterEach(() => {
  mounted.splice(0).forEach(wrapper => wrapper.unmount())
  Object.defineProperty(window, 'location', { configurable: true, value: originalLocation })
})

describe('MCP authorization through existing sign-in flows', () => {
  it('returns to the original OAuth query after password login', async () => {
    const wrapper = mount(LoginView, {
      global: {
        stubs: {
          AuthLayout: { template: '<div><slot /><slot name="footer" /></div>' },
          DingTalkOAuthSection: true, EmailOAuthButtons: true, Icon: true, LinuxDoOAuthSection: true,
          LoginAgreementPrompt: true, OidcOAuthSection: true, RouterLink: true, TotpLoginModal: true,
          TurnstileWidget: true, WechatOAuthSection: true
        }
      }
    })
    mounted.push(wrapper)
    await flushPromises()
    await wrapper.get('#email').setValue('user@example.com')
    await wrapper.get('#password').setValue('local-test-password')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(login).toHaveBeenCalledTimes(1)
    expect(push).toHaveBeenCalledWith(authorizationPath)
  })

  it.each([
    ['github', EmailOAuthButtons, { githubEnabled: true }],
    ['google', EmailOAuthButtons, { googleEnabled: true }],
    ['linuxdo', LinuxDoOAuthSection, {}],
    ['oidc', OidcOAuthSection, {}],
    ['dingtalk', DingTalkOAuthSection, {}],
    ['wechat', WechatOAuthSection, {}]
  ] as const)('preserves the entire return path when starting %s sign-in', async (provider, component, props) => {
    const wrapper = mount(component, { props, global: { stubs: { Icon: true } } })
    mounted.push(wrapper)
    await wrapper.get('button').trigger('click')
    const event = wrapper.emitted('start')?.[0]?.[0] as { provider: string; params: Record<string, string> }
    expect(event.provider).toBe(provider)
    expect(event.params.redirect).toBe(authorizationPath)
    const { buildOAuthLoginStartURL } = await import('@/api/auth')
    const start = new URL(buildOAuthLoginStartURL(event), 'https://platform.example.com')
    expect(start.searchParams.get('redirect')).toBe(authorizationPath)
  })

  it.each([
    ['email oauth', '/auth/oauth/callback', OAuthCallbackView],
    ['linuxdo', '/auth/linuxdo/callback', LinuxDoCallbackView],
    ['oidc', '/auth/oidc/callback', OidcCallbackView],
    ['dingtalk', '/auth/dingtalk/callback', DingTalkCallbackView],
    ['wechat', '/auth/wechat/callback', WechatCallbackView]
  ] as const)('%s callback preserves encoded and unencoded MCP redirects and blocks open redirects', async (_name, path, component) => {
    const stubs = { AuthLayout: { template: '<div><slot /></div>' }, PendingOAuthCreateAccountForm: true, TotpLoginModal: true, Icon: true }
    route.path = path
    route.query = {}

    // Encoded query with reserved chars
    exchangeCompletion.mockResolvedValueOnce({ access_token: 'test-session', redirect: authorizationPath })
    mounted.push(mount(component, { global: { stubs } }))
    await flushPromises()
    expect(replace).toHaveBeenLastCalledWith(authorizationPath)

    // Unencoded https:// inside redirect_uri query parameter
    exchangeCompletion.mockResolvedValueOnce({ access_token: 'test-session', redirect: unencodedAuthorizationPath })
    mounted.push(mount(component, { global: { stubs } }))
    await flushPromises()
    expect(replace).toHaveBeenLastCalledWith(unencodedAuthorizationPath)

    // Open redirect negative cases
    for (const unsafe of ['https://evil.example/phish', '//evil.example/phish', '/\\evil.example']) {
      exchangeCompletion.mockResolvedValueOnce({ access_token: 'test-session', redirect: unsafe })
      mounted.push(mount(component, { global: { stubs } }))
      await flushPromises()
      expect(replace).toHaveBeenLastCalledWith('/dashboard')
    }
  })

  it('dingtalk email completion preserves unencoded MCP redirects and blocks open redirects', async () => {
    const formStub = {
      template: '<button data-testid="submit-form" @click="$emit(\'submit\', { email: \'a@b.com\', password: \'pw123456\' })">go</button>'
    }
    const stubs = { AuthLayout: { template: '<div><slot /></div>' }, PendingOAuthCreateAccountForm: formStub }
    route.path = '/auth/dingtalk/email-completion'
    route.query = {}

    apiPost.mockResolvedValueOnce({ data: { access_token: 'tok', redirect: unencodedAuthorizationPath } })
    const wrapper1 = mount(DingTalkEmailCompletionView, { global: { stubs } })
    mounted.push(wrapper1)
    await wrapper1.get('[data-testid="submit-form"]').trigger('click')
    await flushPromises()
    expect(replace).toHaveBeenLastCalledWith(unencodedAuthorizationPath)

    apiPost.mockResolvedValueOnce({ data: { access_token: 'tok', redirect: 'https://evil.example/phish' } })
    const wrapper2 = mount(DingTalkEmailCompletionView, { global: { stubs } })
    mounted.push(wrapper2)
    await wrapper2.get('[data-testid="submit-form"]').trigger('click')
    await flushPromises()
    expect(replace).toHaveBeenLastCalledWith('/dashboard')
  })
})
