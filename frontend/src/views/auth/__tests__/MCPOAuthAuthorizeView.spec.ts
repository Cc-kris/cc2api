import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import MCPOAuthAuthorizeView from '../MCPOAuthAuthorizeView.vue'
import type { MCPAuthorization, MCPConsent } from '@/api/mcp'

const { auth, previewAuthorization, authorize, routeState, assign } = vi.hoisted(() => ({
  auth: { isAdmin: false, user: { email: 'user@example.com' } },
  previewAuthorization: vi.fn(), authorize: vi.fn(), assign: vi.fn(),
  routeState: { current: {} as { fullPath: string; query: Record<string, unknown> } }
}))
vi.mock('vue-router', () => ({ useRoute: () => routeState.current }))
vi.mock('@/api/mcp', () => ({ mcpAPI: { previewAuthorization, authorize } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({
  default: {
    props: ['controller'],
    template: '<div v-if="controller.visible.value" data-testid="step-up"><button data-testid="step-up-verify" @click="controller.onVerified()">Verify</button><button data-testid="step-up-cancel" @click="controller.onCancel()">Cancel</button></div>'
  }
}))

const longClientID = 'mcp_client_' + 'n'.repeat(22) + '.' + 'p'.repeat(160) + '.' + 's'.repeat(43)
const request: MCPAuthorization = {
  response_type: 'code', client_id: longClientID, redirect_uri: 'https://client.example.com/callback?workspace=team',
  scope: 'mcp', state: 'opaque+value&with=reserved?characters', code_challenge: 'a'.repeat(43),
  code_challenge_method: 'S256', resource: 'https://api.example.com/api/v1/mcp'
}
const consent: MCPConsent = {
  client_id: request.client_id, client_name: 'Desktop assistant', redirect_uri: request.redirect_uri,
  resource: request.resource, scope: 'mcp'
}
const redirectURL = `${request.redirect_uri}&code=opaque-code&state=encoded-state`
const originalLocation = window.location
const mounted: ReturnType<typeof mount>[] = []

function render() {
  const wrapper = mount(MCPOAuthAuthorizeView, { global: { stubs: { Icon: true, RouterLink: true } } })
  mounted.push(wrapper)
  return wrapper
}

beforeEach(() => {
  vi.clearAllMocks()
  auth.isAdmin = false
  routeState.current = reactive({ fullPath: '/oauth/mcp/authorize?request=1', query: { ...request } })
  previewAuthorization.mockResolvedValue({ ...consent })
  authorize.mockResolvedValue({ redirect_url: redirectURL })
  Object.defineProperty(window, 'location', { configurable: true, value: { ...originalLocation, assign } })
})

afterEach(() => {
  mounted.splice(0).forEach(wrapper => wrapper.unmount())
  Object.defineProperty(window, 'location', { configurable: true, value: originalLocation })
})

describe('MCP OAuth consent', () => {
  it('previews the exact query, truncates long client IDs with title, and waits for explicit consent', async () => {
    const wrapper = render()
    await flushPromises()
    expect(previewAuthorization).toHaveBeenCalledWith(request)
    expect(wrapper.get('[data-testid="client-name"]').text()).toBe(consent.client_name)
    const clientIdEl = wrapper.get('[data-testid="client-id"]')
    expect(clientIdEl.classes()).toContain('truncate')
    expect(clientIdEl.attributes('title')).toBe(longClientID)
    expect(wrapper.get('[data-testid="redirect-origin"]').text()).toBe('https://client.example.com')
    expect(wrapper.get('[data-testid="redirect-uri"]').text()).toBe(request.redirect_uri)
    expect(wrapper.text()).toContain('mcp.untrustedApplicationHint')
    expect(authorize).not.toHaveBeenCalled()
    expect(assign).not.toHaveBeenCalled()
    expect(wrapper.find('#mcp-consent-scope option[value="admin"]').exists()).toBe(false)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(authorize).toHaveBeenCalledWith({ authorization: request, approved: true, scope: 'user', read_only: true })
    expect(assign).toHaveBeenCalledWith(redirectURL)
  })

  it('allows an omitted OAuth scope without adding or changing request parameters', async () => {
    delete routeState.current.query.scope
    const wrapper = render()
    await flushPromises()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    const { scope: _scope, ...expected } = request
    expect(previewAuthorization).toHaveBeenCalledWith(expected)
    expect(authorize.mock.calls[0][0].authorization).toEqual(expected)
  })

  it('escapes untrusted application names', async () => {
    previewAuthorization.mockResolvedValue({ ...consent, client_name: '<img src=x onerror=alert(1)>' })
    const wrapper = render()
    await flushPromises()
    expect(wrapper.get('[data-testid="client-name"]').text()).toBe('<img src=x onerror=alert(1)>')
    expect(wrapper.find('[data-testid="client-name"] img').exists()).toBe(false)
  })

  it.each([
    { client_id: ['client-1', 'attacker'] },
    { state: null },
    { resource: undefined },
    { response_type: 'token' },
    { code_challenge_method: 'plain' },
    { code_challenge: 'short' },
    { scope: 'mcp admin' },
    { extra: 'unsupported' }
  ])('blocks malformed requests before preview: %j', async (override) => {
    Object.assign(routeState.current.query, override)
    const wrapper = render()
    await flushPromises()
    expect(previewAuthorization).not.toHaveBeenCalled()
    expect(wrapper.get('[role="alert"]').text()).toBe('mcp.invalidRequest')
    expect(wrapper.find('[data-testid="approve"]').exists()).toBe(false)
    expect(authorize).not.toHaveBeenCalled()
    expect(assign).not.toHaveBeenCalled()
  })

  it('does not offer approval or follow client redirect when preview is rejected', async () => {
    previewAuthorization.mockRejectedValue({ message: 'Unregistered redirect URI' })
    const wrapper = render()
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('Unregistered redirect URI')
    expect(wrapper.find('[data-testid="approve"]').exists()).toBe(false)
    expect(authorize).not.toHaveBeenCalled()
    expect(assign).not.toHaveBeenCalled()
  })

  it('rejects a preview whose client or redirect differs from the request', async () => {
    previewAuthorization.mockResolvedValue({ ...consent, redirect_uri: 'https://unexpected.example/callback' })
    const wrapper = render()
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('mcp.invalidRequest')
    expect(wrapper.find('form').exists()).toBe(false)
  })

  it('rejects unexpected redirect URLs returned by the server on submit', async () => {
    authorize.mockResolvedValue({ redirect_url: 'https://evil.example/callback?code=stolen' })
    const wrapper = render()
    await flushPromises()
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('mcp.invalidRedirect')
    expect(assign).not.toHaveBeenCalled()
  })

  it('denies with the original authorization and follows only the server result', async () => {
    const deniedURL = `${request.redirect_uri}&error=access_denied&state=encoded-state`
    authorize.mockResolvedValue({ redirect_url: deniedURL })
    const wrapper = render()
    await flushPromises()
    await wrapper.get('[data-testid="deny"]').trigger('click')
    await flushPromises()
    expect(authorize).toHaveBeenCalledWith({ authorization: request, approved: false, scope: 'user', read_only: true })
    expect(assign).toHaveBeenCalledWith(deniedURL)
  })

  it('requires admin step-up before retrying approval and keeps selected permissions', async () => {
    auth.isAdmin = true
    authorize.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockResolvedValueOnce({ redirect_url: redirectURL })
    const wrapper = render()
    await flushPromises()
    expect((wrapper.get('#mcp-consent-scope').element as HTMLSelectElement).value).toBe('user')
    await wrapper.get('#mcp-consent-scope').setValue('admin')
    await wrapper.get('#mcp-consent-permissions').setValue('false')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(authorize).toHaveBeenCalledTimes(1)
    expect(assign).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="step-up-verify"]').trigger('click')
    await flushPromises()
    expect(authorize).toHaveBeenCalledTimes(2)
    expect(authorize.mock.calls[1][0]).toEqual({ authorization: request, approved: true, scope: 'admin', read_only: false })
    expect(assign).toHaveBeenCalledWith(redirectURL)
  })

  it('explains that administrator write access always needs two-factor verification', async () => {
    auth.isAdmin = true
    const wrapper = render()
    await flushPromises()
    expect(wrapper.find('[data-testid="admin-write-hint"]').exists()).toBe(false)
    await wrapper.get('#mcp-consent-permissions').setValue('false')
    expect(wrapper.find('[data-testid="admin-write-hint"]').exists()).toBe(false)
    await wrapper.get('#mcp-consent-scope').setValue('admin')
    expect(wrapper.get('[data-testid="admin-write-hint"]').text()).toBe('mcp.adminWriteHint')
    await wrapper.get('#mcp-consent-permissions').setValue('true')
    expect(wrapper.find('[data-testid="admin-write-hint"]').exists()).toBe(false)
  })

  it('surfaces machine credential step-up blocks cleanly', async () => {
    auth.isAdmin = true
    authorize.mockRejectedValueOnce({ code: 'STEP_UP_MCP_OAUTH_FORBIDDEN' })
    const wrapper = render()
    await flushPromises()
    await wrapper.get('#mcp-consent-scope').setValue('admin')
    await wrapper.get('#mcp-consent-permissions').setValue('false')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('stepUp.adminApiKeyForbidden')
    expect(assign).not.toHaveBeenCalled()
  })

  it('cancels admin step-up without granting access', async () => {
    auth.isAdmin = true
    authorize.mockRejectedValue({ reason: 'STEP_UP_REQUIRED' })
    const wrapper = render()
    await flushPromises()
    await wrapper.get('#mcp-consent-scope').setValue('admin')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    await wrapper.get('[data-testid="step-up-cancel"]').trigger('click')
    await flushPromises()
    expect(authorize).toHaveBeenCalledTimes(1)
    expect(assign).not.toHaveBeenCalled()
  })

  it('invalidates stale preview responses and in-flight submissions when route query changes', async () => {
    let resolveFirst!: (value: MCPConsent) => void
    previewAuthorization
      .mockReturnValueOnce(new Promise<MCPConsent>(resolve => { resolveFirst = resolve }))
      .mockResolvedValueOnce({ ...consent, client_id: 'client-2', client_name: 'Second app' })
    const wrapper = render()
    routeState.current.query = { ...request, client_id: 'client-2' }
    routeState.current.fullPath = '/oauth/mcp/authorize?request=2'
    await flushPromises()
    resolveFirst({ ...consent, client_name: 'Stale app' })
    await flushPromises()
    expect(wrapper.get('[data-testid="client-name"]').text()).toBe('Second app')

    let resolveAuthorize!: (value: { redirect_url: string }) => void
    authorize.mockReturnValueOnce(new Promise(resolve => { resolveAuthorize = resolve }))
    await wrapper.get('form').trigger('submit')
    wrapper.unmount()
    resolveAuthorize({ redirect_url: redirectURL })
    await flushPromises()
    expect(assign).not.toHaveBeenCalled()
  })
})
