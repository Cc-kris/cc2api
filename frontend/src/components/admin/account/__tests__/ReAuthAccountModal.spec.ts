import { mount } from '@vue/test-utils'
import { ref } from 'vue'
import { expect, it, vi } from 'vitest'
import type { Account } from '@/types'
import ReAuthAccountModal from '../ReAuthAccountModal.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({}) }))
vi.mock('@/api/admin', () => ({ adminAPI: {} }))
vi.mock('@/components/account/OAuthAuthorizationFlow.vue', () => ({
  default: { render: () => null }
}))

// Only idle render state is available: no authorization actions or credentials.
const idleOAuth = () => ({
  authUrl: ref(''),
  sessionId: ref(''),
  loading: ref(false),
  error: ref('')
})

vi.mock('@/composables/useAccountOAuth', () => ({ useAccountOAuth: () => idleOAuth() }))
vi.mock('@/composables/useOpenAIOAuth', () => ({ useOpenAIOAuth: () => idleOAuth() }))
vi.mock('@/composables/useGeminiOAuth', () => ({ useGeminiOAuth: () => idleOAuth() }))
vi.mock('@/composables/useAntigravityOAuth', () => ({ useAntigravityOAuth: () => idleOAuth() }))
vi.mock('@/composables/useGrokOAuth', () => ({ useGrokOAuth: () => idleOAuth() }))

it('renders the Grok zinc account header without changing the OpenAI green header', async () => {
  const account = { id: 1, name: 'Test account', type: 'oauth', platform: 'grok' } as Account
  const wrapper = mount(ReAuthAccountModal, {
    props: { show: true, account },
    global: { stubs: { BaseDialog: { template: '<div><slot /></div>' } } }
  })
  const gradientClasses = () => wrapper.get('.bg-gradient-to-br').classes()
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
