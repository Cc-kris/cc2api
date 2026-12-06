import { describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { mount, flushPromises } from '@vue/test-utils'

const { createMock } = vi.hoisted(() => ({ createMock: vi.fn().mockResolvedValue({ id: 1 }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { create: createMock, checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }) },
  settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }), getSettings: vi.fn().mockResolvedValue({}) },
  tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
} }))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn() }))
vi.mock('vue-i18n', async () => ({ ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'), useI18n: () => ({ t: (key: string) => key }) }))
import CreateAccountModal from '../CreateAccountModal.vue'

const BaseDialog = defineComponent({ props: ['show'], template: '<div v-if="show"><slot/><slot name="footer"/></div>' })
function mountModal() {
  return mount(CreateAccountModal, { props: { show: true, proxies: [], groups: [] }, global: { stubs: {
    BaseDialog, Icon: true, PlatformIcon: true, Select: true, ProxySelector: true, GroupSelector: true,
    ModelWhitelistSelector: true, OAuthAuthorizationFlow: true, ProxyAdBanner: true
  } } })
}
async function openAIApiKeyModal() {
  const wrapper = mountModal()
  ;(wrapper.vm as any).form.platform = 'openai'
  ;(wrapper.vm as any).accountCategory = 'apikey'
  await flushPromises()
  await wrapper.get('[data-tour="account-form-name"]').setValue('openai account')
  await wrapper.get('input[type="password"]').setValue('test-api-key')
  return wrapper
}

describe('CreateAccountModal OpenAI image size tiers', () => {
  it('omits image size tiers by default', async () => {
    createMock.mockClear()
    const wrapper = await openAIApiKeyModal()

    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(createMock).toHaveBeenCalledTimes(1)
    expect(createMock.mock.calls[0]?.[0]?.extra).not.toHaveProperty('openai_image_size_tiers')
  })

  it('sends restricted tiers when the user deselects tiers', async () => {
    createMock.mockClear()
    const wrapper = await openAIApiKeyModal()

    await wrapper.get('[data-testid="openai-image-size-tier-1K"]').setValue(false)
    await wrapper.get('[data-testid="openai-image-size-tier-2K"]').setValue(false)
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(createMock).toHaveBeenCalledTimes(1)
    expect(createMock.mock.calls[0]?.[0]?.extra?.openai_image_size_tiers).toEqual(['4K'])
  })
})