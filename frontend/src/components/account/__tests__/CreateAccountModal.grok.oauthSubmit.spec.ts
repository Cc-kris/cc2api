import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { defineComponent, h, ref } from 'vue'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import CreateAccountModal from '../CreateAccountModal.vue'

// Synthetic fixtures only. The admin API is mocked at the module boundary, so no request leaves the test.
const spies = vi.hoisted(() => ({
  generateAuthUrl: vi.fn(),
  exchangeCode: vi.fn(),
  createAccount: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    grok: { generateAuthUrl: spies.generateAuthUrl, exchangeCode: spies.exchangeCode },
    accounts: {
      create: spies.createAccount,
      fetchUpstreamModels: vi.fn(),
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
  getAntigravityDefaultModelMapping: vi.fn(),
  getById: vi.fn(),
  syncUpstreamModels: vi.fn()
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))

enableAutoUnmount(afterEach)

const DialogStub = { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' }

// Test double for the OAuth child. It only exposes the auth-code input and a generate button.
// The real child (OAuthAuthorizationFlow.vue) is not mounted here.
const OAuthFlowStub = defineComponent({
  name: 'OAuthFlowStub',
  emits: ['generate-url'],
  setup(_props, { emit, expose }) {
    const authCode = ref('')
    const inputMethod = ref('manual')
    const oauthState = ref('')
    expose({ authCode, inputMethod, oauthState, reset: () => { authCode.value = '' } })
    return () => h('div', [
      h('button', { type: 'button', 'data-testid': 'stub-generate-url', onClick: () => emit('generate-url') }),
      h('input', {
        'data-testid': 'stub-auth-code',
        value: authCode.value,
        onInput: (event: Event) => { authCode.value = (event.target as HTMLInputElement).value }
      })
    ])
  }
})

function mountCreateModal() {
  return mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', fallbackLocale: false, messages: { en } })],
      stubs: {
        BaseDialog: DialogStub,
        Icon: true,
        Select: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        ProxyAdBanner: true,
        OAuthAuthorizationFlow: OAuthFlowStub
      }
    }
  })
}

type Wrapper = ReturnType<typeof mountCreateModal>
type BaseUrlChoice =
  | { kind: 'default' }
  | { kind: 'preset'; index: number }
  | { kind: 'custom'; url: string }

const REGIONAL_URL = 'https://us-east-1.api.x.ai/v1'
const CUSTOM_URL = 'https://relay.example.test/v1'

beforeEach(() => {
  vi.clearAllMocks()
  spies.generateAuthUrl.mockResolvedValue({
    auth_url: 'https://auth.invalid/synthetic',
    session_id: 'synthetic-session',
    state: 'synthetic-state'
  })
  spies.exchangeCode.mockResolvedValue({
    access_token: 'synthetic-access-token',
    token_type: 'Bearer',
    expires_at: 4102444800,
    client_id: 'synthetic-client',
    scope: 'synthetic:scope',
    email: 'synthetic@example.test',
    sub: 'synthetic-sub',
    team_id: 'synthetic-team',
    subscription_tier: 'synthetic',
    entitlement_status: 'active'
  })
  spies.createAccount.mockResolvedValue({ id: 1 })
})

async function openGrokOAuthForm(): Promise<Wrapper> {
  const wrapper = mountCreateModal()
  await flushPromises()
  const grokButton = wrapper.findAll('[data-tour="account-form-platform"] button')
    .find(button => button.text() === 'Grok')!
  await grokButton.trigger('click')
  const oauthCard = wrapper.findAll('[data-tour="account-form-type"] button')
    .find(button => button.findAll('span').some(span => span.text() === 'OAuth'))!
  await oauthCard.trigger('click')
  await wrapper.get('input[data-tour="account-form-name"]').setValue('Synthetic Grok OAuth')
  return wrapper
}

async function chooseBaseUrl(wrapper: Wrapper, choice: BaseUrlChoice) {
  if (choice.kind === 'default') return
  await wrapper.get('[data-testid="grok-custom-base-url-toggle"]').trigger('click')
  if (choice.kind === 'preset') {
    await wrapper.findAll('[data-testid="grok-base-url-preset"]')[choice.index].trigger('click')
    return
  }
  await wrapper.get('[data-testid="grok-custom-base-url-input"]').setValue(choice.url)
}

async function enableHeaderOverride(wrapper: Wrapper) {
  const label = wrapper.findAll('label').find(item => item.text().trim() === 'Header Override')!
  const toggle = label.element.parentElement!.parentElement!.querySelector('button')!
  toggle.click()
  await flushPromises()
  await wrapper.findAll('button').find(item => item.text().trim() === 'Add Header')!.trigger('click')
  await wrapper.get('input[placeholder="Header name (e.g. user-agent)"]').setValue('X-Synthetic-Test')
  await wrapper.get('input[placeholder="Override value (leave empty to skip)"]').setValue('synthetic-override')
}

async function submitGrokOAuthExchange(wrapper: Wrapper) {
  await wrapper.get('form#create-account-form').trigger('submit')
  await flushPromises()
  await wrapper.get('[data-testid="stub-generate-url"]').trigger('click')
  await flushPromises()
  await wrapper.get('[data-testid="stub-auth-code"]').setValue('synthetic-auth-code')
  const exchangeButton = wrapper.findAll('button.btn-primary').find(item => item.attributes('form') === undefined)!
  await exchangeButton.trigger('click')
  await flushPromises()
}

it.each([
  ['server default', { kind: 'default' } as BaseUrlChoice, undefined],
  ['selected regional preset', { kind: 'preset', index: 2 } as BaseUrlChoice, REGIONAL_URL],
  ['typed custom URL', { kind: 'custom', url: CUSTOM_URL } as BaseUrlChoice, CUSTOM_URL]
] as const)('submits the Grok OAuth exchange with %s and the header override', async (_label, choice, expectedBaseUrl) => {
  const wrapper = await openGrokOAuthForm()
  await chooseBaseUrl(wrapper, choice)
  await enableHeaderOverride(wrapper)
  await submitGrokOAuthExchange(wrapper)

  expect(spies.generateAuthUrl).toHaveBeenCalledTimes(1)
  expect(spies.exchangeCode).toHaveBeenCalledTimes(1)
  expect(spies.exchangeCode).toHaveBeenCalledWith({
    session_id: 'synthetic-session',
    state: 'synthetic-state',
    code: 'synthetic-auth-code'
  })
  expect(spies.createAccount).toHaveBeenCalledTimes(1)
  const payload = spies.createAccount.mock.calls[0][0]
  expect(payload).toEqual(expect.objectContaining({
    name: 'Synthetic Grok OAuth',
    platform: 'grok',
    type: 'oauth'
  }))
  expect(payload.credentials).toEqual(expect.objectContaining({
    access_token: 'synthetic-access-token',
    header_override_enabled: true,
    header_overrides: { 'x-synthetic-test': 'synthetic-override' }
  }))
  expect(payload.credentials.base_url).toBe(expectedBaseUrl)
})

it('does not submit the API-key region when the OAuth custom URL is off', async () => {
  const wrapper = mountCreateModal()
  await flushPromises()
  const grokButton = wrapper.findAll('[data-tour="account-form-platform"] button').find(button => button.text() === 'Grok')!
  await grokButton.trigger('click')
  await wrapper.get('[data-testid="grok-account-type-api-key"]').trigger('click')
  await flushPromises()
  await wrapper.findAll('[data-testid="grok-base-url-preset"]')[2].trigger('click')
  const oauthCard = wrapper.findAll('[data-tour="account-form-type"] button').find(button => button.findAll('span').some(span => span.text() === 'OAuth'))!
  await oauthCard.trigger('click')
  await wrapper.get('input[data-tour="account-form-name"]').setValue('Synthetic Grok OAuth')
  await submitGrokOAuthExchange(wrapper)
  expect(spies.createAccount).toHaveBeenCalledTimes(1)
  expect(spies.createAccount.mock.calls[0][0].credentials).not.toHaveProperty('base_url')
})
