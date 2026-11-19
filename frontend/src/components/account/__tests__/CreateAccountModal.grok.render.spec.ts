import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import CreateAccountModal from '../CreateAccountModal.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: {
    settings: {
      getWebSearchEmulationConfig: async () => ({ enabled: false }),
      getSettings: async () => ({})
    },
    tlsFingerprintProfiles: { list: async () => [] }
  }
}))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn() }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))

enableAutoUnmount(afterEach)

it.each([
  ['en', 'Grok OAuth account'],
  ['zh', 'Grok OAuth 账号']
] as const)('renders the Grok zinc selection, icons and account type label in %s', async (locale, label) => {
  const wrapper = mount(CreateAccountModal, {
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
