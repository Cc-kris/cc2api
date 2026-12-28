import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { Account } from '@/types'

const { createMock, updateMock, showErrorMock } = vi.hoisted(() => ({
  createMock: vi.fn().mockResolvedValue({ id: 1 }),
  updateMock: vi.fn().mockResolvedValue({ id: 1 }),
  showErrorMock: vi.fn(),
}))

vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: showErrorMock, showSuccess: vi.fn(), showInfo: vi.fn() }) }))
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
  showErrorMock.mockClear()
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
  it.each([
    ['kimi', 'payg', 'https://api.moonshot.cn', 'https://api.moonshot.cn/anthropic'],
    ['kimi', 'coding', 'https://api.kimi.com/coding/v1', 'https://api.kimi.com/coding'],
    ['zhipu', 'payg', 'https://open.bigmodel.cn/api/paas', 'https://open.bigmodel.cn/api/anthropic'],
    ['zhipu', 'coding', 'https://open.bigmodel.cn/api/coding/paas/v4', 'https://open.bigmodel.cn/api/anthropic'],
    ['deepseek', 'payg', 'https://api.deepseek.com', 'https://api.deepseek.com/anthropic'],
    ['minimax', 'payg', 'https://api.minimaxi.com/v1', 'https://api.minimaxi.com/anthropic'],
    ['minimax', 'coding', 'https://api.minimaxi.com/v1', 'https://api.minimaxi.com/anthropic'],
  ] as const)('creates %s (%s) with exact catalog chat & anthropic endpoints', async (platform, mode, chatBase, anthropicBase) => {
    const wrapper = await mountCreate(platform)
    if (platform !== 'deepseek') {
      await wrapper.get('select[name="account_mode"]').setValue(mode)
    }
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: mode,
      base_url: chatBase,
      api_base_urls: { chat_completions: chatBase, anthropic: anthropicBase },
    })
  })

  it('creates opencode_go in go and zen modes with distinct catalog endpoints', async () => {
    const wrapper = await mountCreate('opencode_go')
    expect((wrapper.get('select[name="opencode_account_mode"]').element as HTMLSelectElement).value).toBe('go')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: 'go',
      base_url: 'https://opencode.ai/zen/go/v1',
      api_base_urls: {
        chat_completions: 'https://opencode.ai/zen/go/v1',
        anthropic: 'https://opencode.ai/zen/go',
      },
    })

    createMock.mockClear()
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

  it('never writes official api_base_urls when a custom generic base_url is configured', async () => {
    const wrapper = await mountCreate('command_code')
    ;(wrapper.vm as unknown as { apiKeyBaseUrl: string }).apiKeyBaseUrl = 'https://proxy.example.test/provider'
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    const creds = createMock.mock.calls[0][0].credentials
    expect(creds.base_url).toBe('https://proxy.example.test/provider')
    expect(creds.api_base_urls).toBeUndefined()

    const editWrapper = mountEdit('opencode_go', {
      account_mode: 'go',
      api_protocol: 'adaptive',
      base_url: 'https://proxy.example.test/opencode',
    })
    await flushPromises()
    await editWrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    const updatedCreds = updateMock.mock.calls[0][1].credentials
    expect(updatedCreds.base_url).toBe('https://proxy.example.test/opencode')
    expect(updatedCreds.api_base_urls).toBeUndefined()
  })

  it('supports protocol_rules customize, add, reorder, delete, and restore defaults', async () => {
    const wrapper = await mountCreate('opencode_go')
    await wrapper.get('[data-testid="protocol-rules-customize"]').trigger('click')
    await wrapper.get('[data-testid="protocol-rules-add"]').trigger('click')
    const rowsBefore = wrapper.findAll('[data-testid^="protocol-rule-row-"]')
    const lastIdx = rowsBefore.length - 1
    await wrapper.get(`[data-testid="protocol-rule-pattern-${lastIdx}"]`).setValue('custom-*')
    await wrapper.get(`[data-testid="protocol-rule-protocol-${lastIdx}"]`).setValue('anthropic')
    await wrapper.get(`[data-testid="protocol-rule-up-${lastIdx}"]`).trigger('click')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    const rules = createMock.mock.calls[0][0].credentials.protocol_rules
    expect(Array.isArray(rules)).toBe(true)
    expect(rules[lastIdx - 1]).toEqual({ pattern: 'custom-*', protocol: 'anthropic' })

    createMock.mockClear()
    await wrapper.get('[data-testid="protocol-rules-restore-defaults"]').trigger('click')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).not.toHaveProperty('protocol_rules')
  })

  it('blocks DeepSeek fixed responses mode without explicit responses endpoint', async () => {
    const wrapper = await mountCreate('deepseek')
    await wrapper.get('[data-testid="api-protocol-select"]').setValue('responses')
    await wrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledWith('admin.accounts.deepseekResponsesEndpointRequired')
  })

  it('creates cline with chat_completions endpoint only and typesafe with official endpoint', async () => {
    const clineWrapper = await mountCreate('cline')
    expect(clineWrapper.find('input[name="api_base_url_chat_completions"]').exists()).toBe(true)
    expect(clineWrapper.find('input[name="api_base_url_anthropic"]').exists()).toBe(false)
    expect(clineWrapper.find('input[name="api_base_url_responses"]').exists()).toBe(false)
    await clineWrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      account_mode: 'payg',
      api_protocol: 'chat_completions',
      api_base_urls: { chat_completions: 'https://api.cline.bot/api/v1' },
    })

    createMock.mockClear()
    const tsWrapper = await mountCreate('typesafe')
    expect(tsWrapper.find('[data-testid="multi-protocol-section"]').exists()).toBe(false)
    await tsWrapper.get('form#create-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(createMock.mock.calls[0][0].credentials).toMatchObject({
      base_url: 'https://api.typesafe.ai',
      api_key: 'sk-test-secret',
    })
  })

  it('strips server-managed OpenCode Go extra keys when submitting edits', async () => {
    const wrapper = mountEdit(
      'opencode_go',
      { account_mode: 'go', api_protocol: 'adaptive', base_url: 'https://opencode.ai/zen/go/v1' },
      { opencode_go_usage_auto_refresh: true, opencode_go_usage_snapshot: { status: 'ok' } },
    )
    await flushPromises()
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateMock).toHaveBeenCalledTimes(1)
    const payload = updateMock.mock.calls[0][1]
    expect(payload.credentials).not.toHaveProperty('api_key')
    expect(payload.extra?.opencode_go_usage_auto_refresh).toBeUndefined()
    expect(payload.extra?.opencode_go_usage_snapshot).toBeUndefined()
  })

  it.each([
    ['null', null],
    ['non-array string', 'not-an-array'],
    ['array with null item', [null]],
    ['array with invalid pattern', [{ pattern: 'bad pattern', protocol: 'anthropic' }]],
    ['array with invalid protocol', [{ pattern: 'ok-*', protocol: 'bogus' }]],
    ['array with invalid candidate protocols', [{ pattern: 'ok-*', protocol: 'anthropic', protocols: ['bogus'] }]],
  ] as const)('preserves explicit malformed protocol_rules (%s) on rename and deletes only on restore defaults', async (_label, malformedValue) => {
    const wrapper = mountEdit('opencode_go', {
      account_mode: 'go',
      api_protocol: 'adaptive',
      base_url: 'https://opencode.ai/zen/go/v1',
      protocol_rules: malformedValue,
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="protocol-rules-malformed-warning"]').exists()).toBe(true)

    // Rename only — must preserve the original malformed protocol_rules key verbatim
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateMock).toHaveBeenCalledTimes(1)
    const preservedCreds = updateMock.mock.calls[0][1].credentials
    expect(Object.prototype.hasOwnProperty.call(preservedCreds, 'protocol_rules')).toBe(true)
    expect(preservedCreds.protocol_rules).toEqual(malformedValue)

    // Explicitly restore defaults — now delete protocol_rules
    updateMock.mockClear()
    await wrapper.get('[data-testid="protocol-rules-restore-defaults"]').trigger('click')
    expect(wrapper.find('[data-testid="protocol-rules-malformed-warning"]').exists()).toBe(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateMock).toHaveBeenCalledTimes(1)
    expect(updateMock.mock.calls[0][1].credentials).not.toHaveProperty('protocol_rules')
  })

  it('allows replacing malformed protocol_rules with valid custom rules on command_code', async () => {
    const wrapper = mountEdit('command_code', {
      account_mode: 'payg',
      api_protocol: 'adaptive',
      base_url: 'https://proxy.example.test/cmd',
      protocol_rules: 'broken',
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="protocol-rules-malformed-warning"]').exists()).toBe(true)
    await wrapper.get('[data-testid="protocol-rules-customize"]').trigger('click')
    expect(wrapper.find('[data-testid="protocol-rules-malformed-warning"]').exists()).toBe(false)
    await wrapper.get('[data-testid="protocol-rules-add"]').trigger('click')
    const rows = wrapper.findAll('[data-testid^="protocol-rule-row-"]')
    const idx = rows.length - 1
    await wrapper.get(`[data-testid="protocol-rule-pattern-${idx}"]`).setValue('my-model-*')
    await wrapper.get(`[data-testid="protocol-rule-protocol-${idx}"]`).setValue('anthropic')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    const savedRules = updateMock.mock.calls[0][1].credentials.protocol_rules
    expect(Array.isArray(savedRules)).toBe(true)
    expect(savedRules[idx]).toEqual({ pattern: 'my-model-*', protocol: 'anthropic' })
  })
})
