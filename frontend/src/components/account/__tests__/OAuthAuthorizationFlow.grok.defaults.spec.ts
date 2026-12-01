import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia } from 'pinia'

vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key })
}))

import type { AuthInputMethod } from '@/composables/useAccountOAuth'
import OAuthAuthorizationFlow from '../OAuthAuthorizationFlow.vue'

// Mirrors the exact prop set CreateAccountModal computes for platform=grok:
// cookie/mobile/session/access/codex options are all off, only refresh-token
// and SSO are on, and manual stays at its default. Grok password authorization
// is disabled at the capability boundary, so no password control may exist
// here regardless of what the capabilities endpoint would have returned.
type GrokFlowProps = {
  addMethod: 'oauth'
  platform: 'grok'
  showCookieOption: boolean
  showRefreshTokenOption: boolean
  showMobileRefreshTokenOption: boolean
  showSessionTokenOption: boolean
  showAccessTokenOption: boolean
  showCodexSessionImportOption: boolean
  showCodexPatOption: boolean
  showSsoOption: boolean
  initialInputMethod?: AuthInputMethod
}

function grokProps(overrides: Partial<GrokFlowProps> = {}): GrokFlowProps {
  return {
    addMethod: 'oauth',
    platform: 'grok',
    showCookieOption: false,
    showRefreshTokenOption: true,
    showMobileRefreshTokenOption: false,
    showSessionTokenOption: false,
    showAccessTokenOption: false,
    showCodexSessionImportOption: false,
    showCodexPatOption: false,
    showSsoOption: true,
    ...overrides
  }
}

function mountGrokFlow(overrides: Partial<GrokFlowProps> = {}) {
  return mount(OAuthAuthorizationFlow, {
    props: grokProps(overrides),
    global: { plugins: [createPinia()], stubs: { Icon: true } }
  })
}

function methodValues(wrapper: ReturnType<typeof mountGrokFlow>): string[] {
  return wrapper
    .findAll('input[type="radio"]')
    .map((input) => input.attributes('value') ?? '')
    .sort()
}

describe('OAuthAuthorizationFlow Grok defaults', () => {
  it('defaults to manual and offers exactly manual / refresh-token / SSO', () => {
    const wrapper = mountGrokFlow()

    expect(methodValues(wrapper)).toEqual(['manual', 'refresh_token', 'sso_cookie'])
    expect(wrapper.get<HTMLInputElement>('input[value="manual"]').element.checked).toBe(true)
    expect(wrapper.get<HTMLInputElement>('input[value="refresh_token"]').element.checked).toBe(false)
    expect(wrapper.get<HTMLInputElement>('input[value="sso_cookie"]').element.checked).toBe(false)
    wrapper.unmount()
  })

  it('renders no password or cookie authorization control', () => {
    const wrapper = mountGrokFlow()

    expect(wrapper.find('input[type="password"]').exists()).toBe(false)
    expect(wrapper.find('input[value="password"]').exists()).toBe(false)
    expect(wrapper.find('input[value="cookie"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps the manual panel when every optional method is disabled', () => {
    const wrapper = mountGrokFlow({ showRefreshTokenOption: false, showSsoOption: false })

    // One method left means the selector collapses, but manual must stay usable.
    expect(methodValues(wrapper)).toEqual([])
    expect(wrapper.text()).toContain('admin.accounts.oauth.grok.followSteps')
    expect(wrapper.find('input[type="password"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('switches methods through the radios and reports the choice', async () => {
    const wrapper = mountGrokFlow()

    await wrapper.get('input[value="sso_cookie"]').setValue(true)
    expect(wrapper.emitted('update:inputMethod')?.at(-1)).toEqual(['sso_cookie'])

    await wrapper.get('input[value="manual"]').setValue(true)
    expect(wrapper.emitted('update:inputMethod')?.at(-1)).toEqual(['manual'])
    wrapper.unmount()
  })

  it('honours an explicit initial input method from the parent', () => {
    const wrapper = mountGrokFlow({ initialInputMethod: 'refresh_token' })

    expect(wrapper.get<HTMLInputElement>('input[value="refresh_token"]').element.checked).toBe(true)
    expect(wrapper.get<HTMLInputElement>('input[value="manual"]').element.checked).toBe(false)
    wrapper.unmount()
  })

  // V06-AC40 "capabilities 可成功/失败 … 密码默认禁用且最终 UI 隐藏，
  // capabilities 失败隐藏或切 manual". The Grok flow never probes the
  // capability endpoint, so there is no response — success, failure, or an
  // adversarial password_enabled=true — that can switch the password method on.
  // The real capability constant is proven in the Go handler test; this case
  // pins the fail-closed UI contract for every possible network answer.
  it('stays fail-closed whatever a capabilities probe would answer', async () => {
    const originalFetch = globalThis.fetch
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input)
      if (url.includes('capabilities')) {
        return new Response(JSON.stringify({ password_enabled: true }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' }
        })
      }
      return new Response('{}', { status: 500 })
    })
    globalThis.fetch = fetchMock as typeof globalThis.fetch

    try {
      const wrapper = mountGrokFlow()
      await new Promise((resolve) => setTimeout(resolve, 0))

      expect(wrapper.find('input[type="password"]').exists()).toBe(false)
      expect(wrapper.find('input[value="password"]').exists()).toBe(false)
      expect(wrapper.get<HTMLInputElement>('input[value="manual"]').element.checked).toBe(true)
      expect(methodValues(wrapper)).toEqual(['manual', 'refresh_token', 'sso_cookie'])
      expect(fetchMock.mock.calls.some(([input]) => String(input).includes('capabilities'))).toBe(false)
      wrapper.unmount()
    } finally {
      globalThis.fetch = originalFetch
    }
  })
})
