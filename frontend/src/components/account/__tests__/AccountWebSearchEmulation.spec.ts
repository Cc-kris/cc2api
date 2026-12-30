import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import CreateAccountModal from '../CreateAccountModal.vue'
import EditAccountModal from '../EditAccountModal.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { Account } from '@/types'

const { config, create, update } = vi.hoisted(() => ({ config: vi.fn(), create: vi.fn(), update: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { create, update },
  settings: { getWebSearchEmulationConfig: config, getSettings: async () => ({}) },
  tlsFingerprintProfiles: { list: async () => [] }
} }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))

enableAutoUnmount(afterEach)
const plugins = (locale: 'en' | 'zh') => [createI18n({ legacy: false, locale, messages: { en, zh } })]
const stubs = {
  BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
  Icon: true, PlatformIcon: true, ProxySelector: true, GroupSelector: true, ModelWhitelistSelector: true
}
const field = 'select[aria-describedby]'
function account(extra = {}): Account {
  return {
    id: 42, name: 'Fixture API key', platform: 'openai', type: 'apikey', status: 'active',
    credentials: { api_key: 'fixture-only', base_url: 'http://127.0.0.1:9' }, extra,
    concurrency: 1, priority: 1, rate_multiplier: 1, proxy_id: null, group_ids: [], upstream_cost_multiplier: '1.0000'
  } as Account
}
function edit(row: Account, locale: 'en' | 'zh' = 'en') {
  return mount(EditAccountModal, { props: { show: true, account: row, proxies: [], groups: [] }, global: { plugins: plugins(locale), stubs } })
}

beforeEach(() => {
  config.mockReset().mockResolvedValue({ enabled: true, providers: [{ name: 'fixture' }] })
  create.mockReset().mockImplementation(async payload => ({ ...account(), ...payload }))
  update.mockReset().mockImplementation(async (_, payload) => ({ ...account(), ...payload }))
})

describe('Messages web search account override', () => {
  it('creates an OpenAI API key with an explicit mode and displays localized, associated options', async () => {
    const wrapper = mount(CreateAccountModal, { props: { show: true, proxies: [], groups: [] }, global: { plugins: plugins('en'), stubs } })
    await flushPromises()
    await wrapper.get('[data-tour="account-form-name"]').setValue('Fixture create')
    const platform = wrapper.findAll('[data-tour="account-form-platform"] button').find(button => button.text() === 'OpenAI')!
    await platform.trigger('click')
    expect(wrapper.find(field).exists()).toBe(false)
    const key = wrapper.findAll('[data-tour="account-form-type"] button').find(button => button.text().startsWith('API Key'))!
    await key.trigger('click')
    const control = wrapper.get<HTMLSelectElement>(field)
    expect(wrapper.get(`label[for="${control.element.id}"]`).text()).toBe('Web Search Emulation')
    expect(control.findAll('option').map(option => option.text())).toEqual(['Inherit channel setting', 'Enabled', 'Disabled'])
    expect(wrapper.get(`#${control.attributes('aria-describedby')}`).text()).toContain('Messages web_search')
    expect(control.element.value).toBe('default')
    await control.setValue('enabled')
    await wrapper.get('input[type="password"]').setValue('fixture-only')
    await wrapper.get('#create-account-form').trigger('submit')
    await flushPromises()
    expect(create).toHaveBeenCalledTimes(1)
    expect(create.mock.calls[0][0]).toMatchObject({ platform: 'openai', type: 'apikey', extra: { web_search_emulation: 'enabled' } })
  })

  it('reloads explicit values, writes disabled, and removes only the override when inheriting', async () => {
    const wrapper = edit(account({ web_search_emulation: 'enabled', synthetic_unrelated: 'preserve' }), 'zh')
    await flushPromises()
    const control = wrapper.get<HTMLSelectElement>(field)
    expect(wrapper.get(`label[for="${control.element.id}"]`).text()).toBe('Web Search 模拟')
    expect(control.findAll('option').map(option => option.text())).toEqual(['继承渠道设置', '开启', '关闭'])
    expect(control.element.value).toBe('enabled')
    await control.setValue('disabled')
    await wrapper.get('#edit-account-form').trigger('submit')
    await flushPromises()
    expect(update.mock.calls[0][1].extra).toMatchObject({ web_search_emulation: 'disabled', synthetic_unrelated: 'preserve' })
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, account: account(update.mock.calls[0][1].extra) })
    expect(wrapper.get<HTMLSelectElement>(field).element.value).toBe('disabled')
    await wrapper.get(field).setValue('default')
    await wrapper.get('#edit-account-form').trigger('submit')
    await flushPromises()
    expect(update.mock.calls[1][1].extra).not.toHaveProperty('web_search_emulation')
    expect(update.mock.calls[1][1].extra).toHaveProperty('synthetic_unrelated', 'preserve')
  })

  it.each([[true, 'enabled'], [false, 'default']] as const)('reads legacy %s as %s for Anthropic API keys', async (legacy, mode) => {
    const wrapper = edit({ ...account({ web_search_emulation: legacy }), platform: 'anthropic' })
    await flushPromises()
    expect(wrapper.get<HTMLSelectElement>(field).element.value).toBe(mode)
  })

  it.each([['openai', 'oauth'], ['openai', 'setup-token'], ['anthropic', 'setup-token'], ['gemini', 'apikey']] as const)('does not offer the override for %s %s', async (platform, type) => {
    const wrapper = edit({ ...account(), platform, type })
    await flushPromises()
    expect(wrapper.find(field).exists()).toBe(false)
  })

  it('does not overwrite a stored value when the global setting hides the field', async () => {
    config.mockResolvedValue({ enabled: false, providers: [] })
    const wrapper = edit(account({ web_search_emulation: 'disabled' }))
    await flushPromises()
    expect(wrapper.find(field).exists()).toBe(false)
    await wrapper.get('#edit-account-form').trigger('submit')
    await flushPromises()
    expect(update.mock.calls[0][1].extra.web_search_emulation).toBe('disabled')
  })
})
