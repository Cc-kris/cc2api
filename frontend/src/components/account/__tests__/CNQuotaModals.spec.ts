import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { Account } from '@/types'

const { createMock, updateMock } = vi.hoisted(() => ({
  createMock: vi.fn().mockResolvedValue({ id: 1 }),
  updateMock: vi.fn().mockResolvedValue({ id: 1 })
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: {
    create: createMock, update: updateMock,
    checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
    listUpstreamMultiplierChanges: vi.fn().mockResolvedValue({ items: [], total: 0 })
  },
  settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }), getSettings: vi.fn().mockResolvedValue({}) },
  tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
} }))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn().mockResolvedValue({}) }))
vi.mock('vue-i18n', async () => ({ ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'), useI18n: () => ({ t: (key: string) => key }) }))

import CreateAccountModal from '../CreateAccountModal.vue'
import EditAccountModal from '../EditAccountModal.vue'

const BaseDialog = defineComponent({ props: ['show'], template: '<div v-if="show"><slot/><slot name="footer"/></div>' })
const global = { stubs: {
  BaseDialog, Icon: true, PlatformIcon: true, Select: true, ProxySelector: true, GroupSelector: true,
  ModelWhitelistSelector: true, OAuthAuthorizationFlow: true, ProxyAdBanner: true
} }
const wrappers: VueWrapper[] = []
afterEach(() => wrappers.splice(0).forEach(wrapper => wrapper.unmount()))
beforeEach(() => { createMock.mockClear(); updateMock.mockClear() })

interface CreateState {
  form: { platform: string; name: string }
  apiKeyBaseUrl: string
  apiBaseUrls: { chat_completions: string; anthropic: string; responses: string }
}

async function createModal(platform: 'kimi' | 'zhipu' | 'deepseek') {
  const wrapper = mount(CreateAccountModal, { props: { show: true, proxies: [], groups: [] }, global })
  wrappers.push(wrapper)
  const state = wrapper.vm as unknown as CreateState
  state.form.platform = platform
  await flushPromises()
  await wrapper.get('[data-tour="account-form-name"]').setValue('Synthetic coding account')
  await wrapper.get('input[type="password"]').setValue('synthetic-key')
  return { wrapper, state }
}

function editModal(credentials: Record<string, unknown>, platform: 'kimi' | 'zhipu' = 'zhipu') {
  const account = {
    id: 1, name: 'Synthetic coding account', platform, type: 'apikey', credentials,
    credentials_status: { has_api_key: true }, extra: {}, concurrency: 1, priority: 1,
    rate_multiplier: 1, status: 'active', group_ids: [], proxy_id: null, expires_at: null
  } as unknown as Account
  const wrapper = mount(EditAccountModal, { props: { show: true, account, proxies: [], groups: [] }, global })
  wrappers.push(wrapper)
  return wrapper
}

describe('Coding quota account modals', () => {
  it.each([
    ['kimi', 'https://api.kimi.com/coding/v1', 'https://api.kimi.com/coding'],
    ['zhipu', 'https://open.bigmodel.cn/api/coding/paas/v4', 'https://open.bigmodel.cn/api/anthropic']
  ] as const)('creates %s Coding Plan with matching default protocol endpoints', async (platform, chatBase, anthropicBase) => {
    const { wrapper } = await createModal(platform)
    await wrapper.get('select[name="account_mode"]').setValue('coding')
    await wrapper.get('input[name="quota_url"]').setValue('https://custom.example.test/quota')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock).toHaveBeenCalledTimes(1)
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: 'coding', api_key: 'synthetic-key', base_url: chatBase,
      api_base_urls: { chat_completions: chatBase, anthropic: anthropicBase }, quota_url: 'https://custom.example.test/quota'
    })
  })

  it('uses Coding defaults when all base URL inputs are cleared', async () => {
    const { wrapper, state } = await createModal('kimi')
    await wrapper.get('select[name="account_mode"]').setValue('coding')
    state.apiKeyBaseUrl = ''
    state.apiBaseUrls.chat_completions = ''
    state.apiBaseUrls.anthropic = ''
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      base_url: 'https://api.kimi.com/coding/v1',
      api_base_urls: { chat_completions: 'https://api.kimi.com/coding/v1', anthropic: 'https://api.kimi.com/coding' }
    })
  })

  it('preserves each custom endpoint without injecting official defaults when generic base_url is custom', async () => {
    const { wrapper, state } = await createModal('kimi')
    state.apiKeyBaseUrl = 'https://relay.example.test/base'
    state.apiBaseUrls.anthropic = 'https://api.kimi.ai/coding'
    await wrapper.get('select[name="account_mode"]').setValue('coding')
    expect(state.apiKeyBaseUrl).toBe('https://relay.example.test/base')
    expect(state.apiBaseUrls.anthropic).toBe('https://api.kimi.ai/coding')
    expect(state.apiBaseUrls.chat_completions).toBe('')
  })

  it('submits team IDs from the shared fields', async () => {
    const { wrapper } = await createModal('zhipu')
    await wrapper.get('select[name="account_mode"]').setValue('coding')
    await wrapper.get('input[name="zhipu_organization"]').setValue(' org-synthetic ')
    await wrapper.get('input[name="zhipu_project"]').setValue(' proj_synthetic ')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({ zhipu_organization: 'org-synthetic', zhipu_project: 'proj_synthetic' })
  })

  it('hydrates team fields and clears them back to a personal plan without replacing the key', async () => {
    const wrapper = editModal({
      account_mode: 'coding', zhipu_organization: 'org-synthetic', zhipu_project: 'proj_synthetic',
      quota_url: 'https://custom.example.test/quota', unrelated: 'keep'
    })
    await flushPromises()
    expect((wrapper.get('input[name="zhipu_organization"]').element as HTMLInputElement).value).toBe('org-synthetic')
    expect((wrapper.get('input[name="zhipu_project"]').element as HTMLInputElement).value).toBe('proj_synthetic')
    await wrapper.get('input[name="zhipu_organization"]').setValue('')
    await wrapper.get('input[name="quota_url"]').setValue('')
    await wrapper.get('input[name="balance_url"]').setValue('https://custom.example.test/balance')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateMock).toHaveBeenCalledTimes(1)
    const credentials = updateMock.mock.calls[0][1].credentials
    expect(credentials).toMatchObject({ account_mode: 'coding', balance_url: 'https://custom.example.test/balance', unrelated: 'keep' })
    for (const key of ['quota_url', 'zhipu_organization', 'zhipu_project', 'api_key']) expect(credentials).not.toHaveProperty(key)
  })

  it('edits cleared Kimi endpoints using the current plan default', async () => {
    const wrapper = editModal({ account_mode: 'payg' }, 'kimi')
    await flushPromises()
    await wrapper.get('select[name="account_mode"]').setValue('coding')
    const state = wrapper.vm as unknown as { editBaseUrl: string; apiBaseUrls: CreateState['apiBaseUrls'] }
    state.editBaseUrl = ''
    state.apiBaseUrls.chat_completions = ''
    state.apiBaseUrls.anthropic = ''
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateMock.mock.calls[0][1].credentials).toMatchObject({
      account_mode: 'coding', base_url: 'https://api.kimi.com/coding/v1',
      api_base_urls: { chat_completions: 'https://api.kimi.com/coding/v1', anthropic: 'https://api.kimi.com/coding' }
    })
  })

  it('does not offer Coding or team fields for DeepSeek', async () => {
    const { wrapper } = await createModal('deepseek')
    expect(wrapper.find('select[name="account_mode"]').exists()).toBe(false)
    expect(wrapper.find('input[name="zhipu_organization"]').exists()).toBe(false)
    expect(wrapper.find('input[name="quota_url"]').exists()).toBe(true)
  })
})
