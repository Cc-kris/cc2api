import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import CreateAccountModal from '../CreateAccountModal.vue'

const diagnosticsSpies = vi.hoisted(() => ({
  getById: vi.fn(),
  syncUpstreamModels: vi.fn(),
  fetchUpstreamModels: vi.fn(),
  getGrokMediaEligibility: vi.fn(),
  createAccount: vi.fn().mockResolvedValue({ id: 1 })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      fetchUpstreamModels: diagnosticsSpies.fetchUpstreamModels,
      getGrokMediaEligibility: diagnosticsSpies.getGrokMediaEligibility,
      create: diagnosticsSpies.createAccount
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
  getById: diagnosticsSpies.getById,
  syncUpstreamModels: diagnosticsSpies.syncUpstreamModels
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))

enableAutoUnmount(afterEach)

function mountCreateModal(locale: 'en' | 'zh' = 'en') {
  return mount(CreateAccountModal, {
    props: { show: true, proxies: [], groups: [] },
    global: {
      plugins: [createI18n({ legacy: false, locale, fallbackLocale: false, messages: { en, zh } })],
      stubs: {
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' },
        Icon: true,
        Select: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        OAuthAuthorizationFlow: true,
        ProxyAdBanner: true
      }
    }
  })
}

it('shows the basic group selector in simple mode', async () => {
  const wrapper = mountCreateModal()
  await flushPromises()
  expect(wrapper.findComponent({ name: 'GroupSelector' }).exists()).toBe(true)
  expect(wrapper.findComponent({ name: 'GroupSelector' }).props('simpleMode')).toBe(true)
})

it.each([
  ['en', 'Grok OAuth account'],
  ['zh', 'Grok OAuth 账号']
] as const)('renders the Grok zinc selection, icons and account type label in %s', async (locale, label) => {
  const wrapper = mountCreateModal(locale)
  await flushPromises()

  const grokButton = wrapper.findAll('[data-tour="account-form-platform"] button')
    .find(button => button.text() === 'Grok')!
  expect(grokButton.classes()).not.toContain('text-zinc-900')
  await grokButton.trigger('click')
  expect(grokButton.classes()).toEqual(expect.arrayContaining(['text-zinc-900', 'dark:text-zinc-100']))

  const oauthCard = wrapper.findAll('[data-tour="account-form-type"] button')
    .find(button => button.findAll('span').some(span => span.text() === 'OAuth'))!
  expect(oauthCard.classes()).toEqual(expect.arrayContaining(['border-zinc-800', 'bg-zinc-50', 'dark:bg-zinc-900/30']))
  expect(oauthCard.findAll('span').map(span => span.text())).toEqual(['OAuth', label])

  const grokIcon = mount(PlatformIcon, { props: { platform: 'grok' } })
  const grokPath = grokIcon.get('path').attributes('d')
  expect(grokPath).toBeTruthy()
  expect(grokButton.get('svg path').attributes('d')).toBe(grokPath)
  expect(oauthCard.get('.bg-zinc-900 svg path').attributes('d')).toBe(grokPath)
})

it('sends no Grok diagnostics, sync or media eligibility request while creating a Grok OAuth account', async () => {
  const wrapper = mountCreateModal()
  await flushPromises()
  const grokButton = wrapper.findAll('[data-tour="account-form-platform"] button')
    .find(button => button.text() === 'Grok')!
  await grokButton.trigger('click')
  const oauthCard = wrapper.findAll('[data-tour="account-form-type"] button')
    .find(button => button.findAll('span').some(span => span.text() === 'OAuth'))!
  await oauthCard.trigger('click')
  await flushPromises()

  expect(diagnosticsSpies.getById).not.toHaveBeenCalled()
  expect(diagnosticsSpies.syncUpstreamModels).not.toHaveBeenCalled()
  expect(diagnosticsSpies.fetchUpstreamModels).not.toHaveBeenCalled()
  expect(diagnosticsSpies.getGrokMediaEligibility).not.toHaveBeenCalled()
})

it('exposes endpoint presets on both Grok create paths', async () => {
  const wrapper = mountCreateModal()
  await flushPromises()
  const grokButton = wrapper.findAll('[data-tour="account-form-platform"] button')
    .find(button => button.text() === 'Grok')!
  await grokButton.trigger('click')

  const presets = () => wrapper.findAll('[data-testid="grok-base-url-preset"]')
  expect(presets()).toHaveLength(0)
  await wrapper.get('[data-testid="grok-custom-base-url-toggle"]').trigger('click')
  expect(presets()).toHaveLength(5)
  await presets()[0].trigger('click')
  expect(wrapper.get<HTMLInputElement>('[data-testid="grok-custom-base-url-input"]').element.value)
    .toBe('https://cli-chat-proxy.grok.com/v1')

  await wrapper.get('[data-testid="grok-account-type-api-key"]').trigger('click')
  expect(presets()).toHaveLength(5)
  const baseUrl = wrapper.get<HTMLInputElement>('input[placeholder="https://api.x.ai/v1"]')
  expect(baseUrl.element.value).toBe('https://api.x.ai/v1')
  expect(wrapper.find('input[type="password"][placeholder="xai-..."]').exists()).toBe(true)
  await presets()[2].trigger('click')
  expect(baseUrl.element.value).toBe('https://us-east-1.api.x.ai/v1')
  expect(diagnosticsSpies.getGrokMediaEligibility).not.toHaveBeenCalled()
})

async function openGrokApiKeyCreate() {
  const wrapper = mountCreateModal()
  await flushPromises()
  const grokButton = wrapper.findAll('[data-tour="account-form-platform"] button')
    .find(button => button.text() === 'Grok')!
  await grokButton.trigger('click')
  await wrapper.get('[data-testid="grok-account-type-api-key"]').trigger('click')
  await flushPromises()
  return wrapper
}

async function submitGrokApiKeyCreate(wrapper: ReturnType<typeof mountCreateModal>) {
  await wrapper.get('input[data-tour="account-form-name"]').setValue('Synthetic Grok API key')
  await wrapper.get('input[type="password"][placeholder="xai-..."]').setValue('xai-synthetic-test-key-0000')
  await wrapper.get('form#create-account-form').trigger('submit')
  await flushPromises()
}

it('sends the default xAI base URL in the Grok API-key create payload', async () => {
  diagnosticsSpies.createAccount.mockClear()
  const wrapper = await openGrokApiKeyCreate()

  await submitGrokApiKeyCreate(wrapper)

  expect(diagnosticsSpies.createAccount).toHaveBeenCalledTimes(1)
  expect(diagnosticsSpies.createAccount).toHaveBeenCalledWith(expect.objectContaining({
    platform: 'grok',
    type: 'apikey',
    credentials: expect.objectContaining({
      base_url: 'https://api.x.ai/v1',
      api_key: 'xai-synthetic-test-key-0000'
    })
  }))
  expect(diagnosticsSpies.getGrokMediaEligibility).not.toHaveBeenCalled()
})

it('sends the selected regional base URL in the Grok API-key create payload', async () => {
  diagnosticsSpies.createAccount.mockClear()
  const wrapper = await openGrokApiKeyCreate()
  await wrapper.findAll('[data-testid="grok-base-url-preset"]')[2].trigger('click')
  expect(wrapper.get<HTMLInputElement>('input[placeholder="https://api.x.ai/v1"]').element.value)
    .toBe('https://us-east-1.api.x.ai/v1')

  await submitGrokApiKeyCreate(wrapper)

  expect(diagnosticsSpies.createAccount).toHaveBeenCalledTimes(1)
  expect(diagnosticsSpies.createAccount).toHaveBeenCalledWith(expect.objectContaining({
    platform: 'grok',
    type: 'apikey',
    credentials: expect.objectContaining({
      base_url: 'https://us-east-1.api.x.ai/v1',
      api_key: 'xai-synthetic-test-key-0000'
    })
  }))
  expect(diagnosticsSpies.getGrokMediaEligibility).not.toHaveBeenCalled()
})
