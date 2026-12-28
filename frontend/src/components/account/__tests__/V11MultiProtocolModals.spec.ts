import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { Account } from '@/types'

const { createMock, updateMock } = vi.hoisted(() => ({
  createMock: vi.fn().mockResolvedValue({ id: 1 }),
  updateMock: vi.fn().mockResolvedValue({ id: 1 }),
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: createMock,
      update: updateMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      listUpstreamMultiplierChanges: vi.fn().mockResolvedValue({ items: [], total: 0 }),
    },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }), getSettings: vi.fn().mockResolvedValue({}) },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) },
  },
}))
vi.mock('@/api/admin/accounts', () => ({ getAntigravityDefaultModelMapping: vi.fn().mockResolvedValue({}) }))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key }),
}))

import CreateAccountModal from '../CreateAccountModal.vue'
import EditAccountModal from '../EditAccountModal.vue'

const BaseDialog = defineComponent({ props: ['show'], template: '<div v-if="show"><slot/><slot name="footer"/></div>' })
const global = {
  stubs: {
    BaseDialog,
    Icon: true,
    PlatformIcon: true,
    Select: true,
    ProxySelector: true,
    GroupSelector: true,
    ModelWhitelistSelector: true,
    OAuthAuthorizationFlow: true,
    ProxyAdBanner: true,
  },
}

const wrappers: VueWrapper[] = []
afterEach(() => wrappers.splice(0).forEach((w) => w.unmount()))
beforeEach(() => {
  createMock.mockClear()
  updateMock.mockClear()
})

async function mountCreate(platform: string) {
  const wrapper = mount(CreateAccountModal, { props: { show: true, proxies: [], groups: [] }, global })
  wrappers.push(wrapper)
  ;(wrapper.vm as unknown as { form: { platform: string } }).form.platform = platform
  await flushPromises()
  await wrapper.get('[data-tour="account-form-name"]').setValue(`Test ${platform}`)
  await wrapper.get('input[type="password"]').setValue('sk-test-secret')
  return wrapper
}

function mountEdit(platform: string, credentials: Record<string, unknown>, extra: Record<string, unknown> = {}) {
  const account = {
    id: 77,
    name: `Edit ${platform}`,
    platform,
    type: 'apikey',
    credentials,
    credentials_status: { has_api_key: true },
    extra,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    proxy_id: null,
    expires_at: null,
  } as unknown as Account
  const wrapper = mount(EditAccountModal, { props: { show: true, account, proxies: [], groups: [] }, global })
  wrappers.push(wrapper)
  return wrapper
}

describe('V11 multi-protocol account modals', () => {
  it('creates minimax with payg/coding mode and CN quota fields', async () => {
    const wrapper = await mountCreate('minimax')
    await wrapper.get('select[name="account_mode"]').setValue('coding')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: 'coding',
      base_url: 'https://api.minimaxi.com/v1',
      api_base_urls: {
        chat_completions: 'https://api.minimaxi.com/v1',
        anthropic: 'https://api.minimaxi.com/v1',
      },
    })
  })

  it('creates opencode_go defaulting to go mode and switches default endpoints to zen', async () => {
    const wrapper = await mountCreate('opencode_go')
    expect((wrapper.get('select[name="opencode_account_mode"]').element as HTMLSelectElement).value).toBe('go')
    await wrapper.get('select[name="opencode_account_mode"]').setValue('zen')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: 'zen',
      base_url: 'https://opencode.ai/zen/v1',
      api_base_urls: {
        chat_completions: 'https://opencode.ai/zen/v1',
        anthropic: 'https://opencode.ai/zen',
      },
    })
  })

  it('creates command_code in single payg mode with no mode selector', async () => {
    const wrapper = await mountCreate('command_code')
    expect(wrapper.find('select[name="account_mode"]').exists()).toBe(false)
    expect(wrapper.find('select[name="opencode_account_mode"]').exists()).toBe(false)
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: 'payg',
      base_url: 'https://api.commandcode.ai/provider/v1',
      api_base_urls: {
        chat_completions: 'https://api.commandcode.ai/provider/v1',
        anthropic: 'https://api.commandcode.ai/provider',
      },
    })
  })

  it('creates cline with chat_completions endpoint only', async () => {
    const wrapper = await mountCreate('cline')
    expect(wrapper.find('input[name="api_base_url_chat_completions"]').exists()).toBe(true)
    expect(wrapper.find('input[name="api_base_url_anthropic"]').exists()).toBe(false)
    expect(wrapper.find('input[name="api_base_url_responses"]').exists()).toBe(false)
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: 'payg',
      api_protocol: 'chat_completions',
      api_base_urls: {
        chat_completions: 'https://api.cline.bot/api/v1',
      },
    })
  })

  it('creates typesafe with default official endpoint and no multi-protocol section', async () => {
    const wrapper = await mountCreate('typesafe')
    expect(wrapper.find('[data-testid="multi-protocol-section"]').exists()).toBe(false)
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      base_url: 'https://api.typesafe.ai',
      api_key: 'sk-test-secret',
    })
  })

  it('hydrates and updates opencode_go without erasing api_key or writing managed extra keys', async () => {
    const wrapper = mountEdit('opencode_go', {
      account_mode: 'go',
      api_protocol: 'adaptive',
      base_url: 'https://opencode.ai/zen/go/v1',
      api_base_urls: {
        chat_completions: 'https://opencode.ai/zen/go/v1',
        anthropic: 'https://opencode.ai/zen/go',
      },
    })
    await flushPromises()
    expect((wrapper.get('select[name="opencode_account_mode"]').element as HTMLSelectElement).value).toBe('go')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateMock).toHaveBeenCalledTimes(1)
    const payload = updateMock.mock.calls[0][1]
    expect(payload.credentials).not.toHaveProperty('api_key')
    expect(payload.extra?.opencode_go_usage_auto_refresh).toBeUndefined()
    expect(payload.extra?.opencode_go_usage_snapshot).toBeUndefined()
  })
})
