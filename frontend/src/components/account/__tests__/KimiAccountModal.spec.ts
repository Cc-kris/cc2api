import { afterEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { Account } from '@/types'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() })
}))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ isSimpleMode: true })
}))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: vi.fn().mockResolvedValue({ id: 1 }),
      update: vi.fn().mockResolvedValue({ id: 1 }),
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      listUpstreamMultiplierChanges: vi.fn().mockResolvedValue({ items: [], total: 0 })
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
  }
}))
vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn().mockResolvedValue({})
}))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key })
}))

import CreateAccountModal from '../CreateAccountModal.vue'
import EditAccountModal from '../EditAccountModal.vue'
import { isKimiCodingOfficialBaseURL, isKimiPaygOfficialBaseURL } from '../credentialsBuilder'

const BaseDialog = defineComponent({
  props: ['show'],
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})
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
    ProxyAdBanner: true
  }
}

const wrappers: VueWrapper[] = []
afterEach(() => wrappers.splice(0).forEach(wrapper => wrapper.unmount()))

async function mountCreate(platform: 'kimi' | 'zhipu' | 'deepseek' = 'kimi') {
  const wrapper = mount(CreateAccountModal, { props: { show: true, proxies: [], groups: [] }, global })
  wrappers.push(wrapper)
  const vm = wrapper.vm as unknown as {
    form: { platform: string }
    apiKeyBaseUrl: string
    apiBaseUrls: { chat_completions: string; anthropic: string; responses: string }
    modelRestrictionMode: 'whitelist' | 'mapping'
    addModelMapping: () => void
  }
  vm.form.platform = platform
  await flushPromises()
  return { wrapper, vm }
}

function mountEdit(accountMode: 'payg' | 'coding', platform: 'kimi' | 'zhipu' = 'kimi') {
  const account = {
    id: 1,
    name: 'Kimi account',
    platform,
    type: 'apikey',
    credentials: { account_mode: accountMode },
    credentials_status: { has_api_key: true },
    extra: {},
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    proxy_id: null,
    expires_at: null
  } as unknown as Account
  const wrapper = mount(EditAccountModal, { props: { show: true, account, proxies: [], groups: [] }, global })
  wrappers.push(wrapper)
  const vm = wrapper.vm as unknown as {
    editBaseUrl: string
    apiBaseUrls: { chat_completions: string; anthropic: string; responses: string }
    modelRestrictionMode: 'whitelist' | 'mapping'
    addModelMapping: () => void
  }
  return { wrapper, vm }
}

describe('Kimi K3 and Moonshot dual-host account modals', () => {
  it('keeps PAYG Moonshot and Kimi Coding locale hints strictly separated in en and zh', () => {
    for (const locale of [en, zh]) {
      const { kimi } = locale.admin.accounts
      expect(kimi.baseUrlHint).toContain('https://api.moonshot.cn')
      expect(kimi.baseUrlHint).toContain('https://api.moonshot.ai')
      expect(kimi.baseUrlHint).not.toContain('api.kimi.com')
      expect(kimi.baseUrlHint).not.toContain('api.kimi.ai')

      expect(kimi.codingBaseUrlHint).toContain('https://api.kimi.com/coding/v1')
      expect(kimi.codingBaseUrlHint).toContain('https://api.kimi.ai/coding')
      expect(kimi.codingBaseUrlHint).not.toContain('api.moonshot.cn')
      expect(kimi.codingBaseUrlHint).not.toContain('api.moonshot.ai')

      expect(kimi.requestModelPlaceholder).toContain('k3')
      expect(kimi.requestModelPlaceholder).toContain('k3-256k')
      expect(kimi.requestModelPlaceholder).toContain('moonshotai/kimi-k3')
      expect(kimi.actualModelPlaceholder).toContain('kimi-k3')
      expect(kimi.actualModelPlaceholder).toContain('kimi-k3[1m]')
    }
    expect(Object.keys(en.admin.accounts.kimi).sort()).toEqual(Object.keys(zh.admin.accounts.kimi).sort())
    expect(Object.keys(en.admin.accounts.kimi.presets).sort()).toEqual(Object.keys(zh.admin.accounts.kimi.presets).sort())
  })

  it('shows Moonshot dual-host presets in CreateAccountModal PAYG mode and hides them in Coding mode', async () => {
    const { wrapper, vm } = await mountCreate('kimi')
    const baseUrlInput = wrapper.get('input[placeholder="https://api.moonshot.cn"]')
    expect(baseUrlInput.exists()).toBe(true)

    const presetRow = wrapper.get('[data-testid="kimi-payg-base-url-presets"]')
    expect(presetRow.text()).toContain('https://api.moonshot.cn')
    expect(presetRow.text()).toContain('https://api.moonshot.ai')
    expect(presetRow.text()).not.toContain('api.kimi.com')
    expect(presetRow.text()).not.toContain('api.kimi.ai')
    expect(wrapper.text()).toContain('admin.accounts.kimi.baseUrlHint')

    const buttons = wrapper.findAll('[data-testid="kimi-base-url-preset"]')
    expect(buttons).toHaveLength(2)
    await buttons[1].trigger('click')
    expect(vm.apiKeyBaseUrl).toBe('https://api.moonshot.ai')
    await buttons[0].trigger('click')
    expect(vm.apiKeyBaseUrl).toBe('https://api.moonshot.cn')

    await wrapper.get('select[name="account_mode"]').setValue('coding')
    await flushPromises()
    expect(wrapper.find('[data-testid="kimi-payg-base-url-presets"]').exists()).toBe(false)
    expect(wrapper.find('input[placeholder="https://api.kimi.com/coding/v1"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('admin.accounts.kimi.codingBaseUrlHint')
    expect(wrapper.text()).toContain('admin.accounts.cnQuota.kimiHint')
    expect(wrapper.text()).not.toContain('admin.accounts.kimi.baseUrlHint')
  })

  it('renders Kimi K3 mapping presets and placeholders in CreateAccountModal', async () => {
    const { wrapper, vm } = await mountCreate('kimi')
    vm.modelRestrictionMode = 'mapping'
    vm.addModelMapping()
    await flushPromises()

    expect(wrapper.find('input[placeholder="admin.accounts.kimi.requestModelPlaceholder"]').exists()).toBe(true)
    expect(wrapper.find('input[placeholder="admin.accounts.kimi.actualModelPlaceholder"]').exists()).toBe(true)

    const text = wrapper.text()
    for (const label of ['Kimi K3', 'Kimi K3 [1M]', 'Moonshot Kimi K3', 'k3→Kimi K3', 'k3-256k→Kimi K3']) {
      expect(text).toContain(label)
    }
  })

  it('keeps other domestic providers free of Kimi presets and placeholders', async () => {
    for (const platform of ['zhipu', 'deepseek'] as const) {
      const { wrapper, vm } = await mountCreate(platform)
      expect(wrapper.find('[data-testid="kimi-payg-base-url-presets"]').exists()).toBe(false)
      vm.modelRestrictionMode = 'mapping'
      vm.addModelMapping()
      await flushPromises()
      expect(wrapper.find('input[placeholder="admin.accounts.kimi.requestModelPlaceholder"]').exists()).toBe(false)
      expect(wrapper.find('input[placeholder="admin.accounts.kimi.actualModelPlaceholder"]').exists()).toBe(false)
      expect(wrapper.text()).not.toContain('admin.accounts.kimi.baseUrlHint')
    }
  })

  it('shows Moonshot dual-host presets and Kimi K3 mappings in EditAccountModal PAYG mode only', async () => {
    const payg = mountEdit('payg', 'kimi')
    await flushPromises()
    expect(payg.wrapper.find('input[placeholder="https://api.moonshot.cn"]').exists()).toBe(true)
    const presetRow = payg.wrapper.get('[data-testid="kimi-payg-base-url-presets"]')
    expect(presetRow.text()).toContain('https://api.moonshot.cn')
    expect(presetRow.text()).toContain('https://api.moonshot.ai')
    expect(presetRow.text()).not.toContain('api.kimi.com')
    expect(payg.wrapper.text()).toContain('admin.accounts.kimi.baseUrlHint')

    const buttons = payg.wrapper.findAll('[data-testid="kimi-base-url-preset"]')
    await buttons[1].trigger('click')
    expect(payg.vm.editBaseUrl).toBe('https://api.moonshot.ai')

    payg.vm.modelRestrictionMode = 'mapping'
    payg.vm.addModelMapping()
    await flushPromises()
    expect(payg.wrapper.find('input[placeholder="admin.accounts.kimi.requestModelPlaceholder"]').exists()).toBe(true)
    expect(payg.wrapper.find('input[placeholder="admin.accounts.kimi.actualModelPlaceholder"]').exists()).toBe(true)
    expect(payg.wrapper.text()).toContain('k3-256k→Kimi K3')

    const coding = mountEdit('coding', 'kimi')
    await flushPromises()
    expect(coding.wrapper.find('[data-testid="kimi-payg-base-url-presets"]').exists()).toBe(false)
    expect(coding.wrapper.find('input[placeholder="https://api.kimi.com/coding/v1"]').exists()).toBe(true)
    expect(coding.wrapper.text()).toContain('admin.accounts.kimi.codingBaseUrlHint')
    expect(coding.wrapper.text()).toContain('admin.accounts.cnQuota.kimiHint')
    expect(coding.wrapper.text()).not.toContain('admin.accounts.kimi.baseUrlHint')
  })

  it('identifies Moonshot PAYG and Kimi Coding official base URLs accurately', () => {
    expect(isKimiPaygOfficialBaseURL('https://api.moonshot.cn')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('https://api.moonshot.cn/')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('https://api.moonshot.ai')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('https://api.moonshot.ai/v1/')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('HTTPS://API.MOONSHOT.AI/v1')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('http://api.moonshot.cn')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('https://api.moonshot.cn:443/v1')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('https://api.moonshot.cn:8443/v1')).toBe(true)
    expect(isKimiPaygOfficialBaseURL('ftp://api.moonshot.cn')).toBe(false)
    expect(isKimiPaygOfficialBaseURL('https://user@api.moonshot.cn')).toBe(false)
    expect(isKimiPaygOfficialBaseURL('https://api.kimi.com/coding/v1')).toBe(false)
    expect(isKimiPaygOfficialBaseURL('https://api.moonshot.cn.example.com')).toBe(false)
    expect(isKimiPaygOfficialBaseURL('https://my-proxy.example.com/v1')).toBe(false)
    expect(isKimiPaygOfficialBaseURL('')).toBe(false)
    expect(isKimiPaygOfficialBaseURL('not-a-url')).toBe(false)

    expect(isKimiCodingOfficialBaseURL('https://api.kimi.com/coding')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.com/coding/')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.com/coding/v1')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.ai/coding')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.ai/coding/v1/')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('http://api.kimi.com/coding/v1')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.com:443/coding/v1')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.ai:8443/coding/v1')).toBe(true)
    expect(isKimiCodingOfficialBaseURL('ftp://api.kimi.com/coding/v1')).toBe(false)
    expect(isKimiCodingOfficialBaseURL('https://user@api.kimi.com/coding/v1')).toBe(false)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.ai/coding-other')).toBe(false)
    expect(isKimiCodingOfficialBaseURL('https://api.kimi.com/v1')).toBe(false)
    expect(isKimiCodingOfficialBaseURL('https://api.moonshot.ai')).toBe(false)
    expect(isKimiCodingOfficialBaseURL('https://my-proxy.example.com/coding/v1')).toBe(false)
    expect(isKimiCodingOfficialBaseURL('')).toBe(false)
  })

  it('replaces official Kimi/Moonshot URLs when toggling mode and preserves custom proxies in CreateAccountModal', async () => {
    const { wrapper, vm } = await mountCreate('kimi')
    const modeSelect = wrapper.get('select[name="account_mode"]')

    // PAYG click https://api.moonshot.ai -> switch to Coding -> replaced with Coding default
    const buttons = wrapper.findAll('[data-testid="kimi-base-url-preset"]')
    await buttons[1].trigger('click')
    expect(vm.apiKeyBaseUrl).toBe('https://api.moonshot.ai')
    await modeSelect.setValue('coding')
    await flushPromises()
    expect(vm.apiKeyBaseUrl).toBe('https://api.kimi.com/coding/v1')

    // Coding input https://api.kimi.ai/coding -> switch to PAYG -> replaced with PAYG default
    vm.apiKeyBaseUrl = 'https://api.kimi.ai/coding'
    await modeSelect.setValue('payg')
    await flushPromises()
    expect(vm.apiKeyBaseUrl).toBe('https://api.moonshot.cn')

    // Coding input https://api.kimi.com/coding -> switch to PAYG -> replaced with PAYG default
    await modeSelect.setValue('coding')
    await flushPromises()
    vm.apiKeyBaseUrl = 'https://api.kimi.com/coding'
    await modeSelect.setValue('payg')
    await flushPromises()
    expect(vm.apiKeyBaseUrl).toBe('https://api.moonshot.cn')

    // Empty URL -> switch mode -> populated with target default
    vm.apiKeyBaseUrl = ''
    await modeSelect.setValue('coding')
    await flushPromises()
    expect(vm.apiKeyBaseUrl).toBe('https://api.kimi.com/coding/v1')

    // Custom proxy URL -> preserved across both mode switches
    vm.apiKeyBaseUrl = 'https://my-proxy.example.com/v1'
    await modeSelect.setValue('payg')
    await flushPromises()
    expect(vm.apiKeyBaseUrl).toBe('https://my-proxy.example.com/v1')
    await modeSelect.setValue('coding')
    await flushPromises()
    expect(vm.apiKeyBaseUrl).toBe('https://my-proxy.example.com/v1')
  })

  it('replaces official Kimi/Moonshot URLs when toggling mode and preserves custom proxies in EditAccountModal', async () => {
    const payg = mountEdit('payg', 'kimi')
    await flushPromises()
    const paygSelect = payg.wrapper.get('select[name="account_mode"]')

    // PAYG click https://api.moonshot.ai -> switch to Coding -> replaced with Coding default
    const buttons = payg.wrapper.findAll('[data-testid="kimi-base-url-preset"]')
    await buttons[1].trigger('click')
    expect(payg.vm.editBaseUrl).toBe('https://api.moonshot.ai')
    await paygSelect.setValue('coding')
    await flushPromises()
    expect(payg.vm.editBaseUrl).toBe('https://api.kimi.com/coding/v1')

    // Coding input https://api.kimi.ai/coding -> switch to PAYG -> replaced with PAYG default
    payg.vm.editBaseUrl = 'https://api.kimi.ai/coding'
    await paygSelect.setValue('payg')
    await flushPromises()
    expect(payg.vm.editBaseUrl).toBe('https://api.moonshot.cn')

    // Coding input https://api.kimi.ai/coding/v1 -> switch to PAYG -> replaced with PAYG default
    await paygSelect.setValue('coding')
    await flushPromises()
    payg.vm.editBaseUrl = 'https://api.kimi.ai/coding/v1'
    await paygSelect.setValue('payg')
    await flushPromises()
    expect(payg.vm.editBaseUrl).toBe('https://api.moonshot.cn')

    // Empty URL -> switch mode -> populated with target default
    payg.vm.editBaseUrl = ''
    await paygSelect.setValue('coding')
    await flushPromises()
    expect(payg.vm.editBaseUrl).toBe('https://api.kimi.com/coding/v1')

    // Custom proxy URL -> preserved across both mode switches
    payg.vm.editBaseUrl = 'https://my-proxy.example.com/v1'
    await paygSelect.setValue('payg')
    await flushPromises()
    expect(payg.vm.editBaseUrl).toBe('https://my-proxy.example.com/v1')
    await paygSelect.setValue('coding')
    await flushPromises()
    expect(payg.vm.editBaseUrl).toBe('https://my-proxy.example.com/v1')
  })

  it('replaces official apiBaseUrls.responses URLs on mode switch while keeping empty and custom proxies intact in CreateAccountModal', async () => {
    const { wrapper, vm } = await mountCreate('kimi')
    const modeSelect = wrapper.get('select[name="account_mode"]')

    // Empty responses stays empty on switch (does not implicitly enable native responses)
    expect(vm.apiBaseUrls.responses).toBe('')
    await modeSelect.setValue('coding')
    await flushPromises()
    expect(vm.apiBaseUrls.responses).toBe('')
    await modeSelect.setValue('payg')
    await flushPromises()
    expect(vm.apiBaseUrls.responses).toBe('')

    // PAYG official responses URL -> switch to Coding -> replaced with Coding default
    vm.apiBaseUrls.responses = 'https://api.moonshot.ai/v1'
    await modeSelect.setValue('coding')
    await flushPromises()
    expect(vm.apiBaseUrls.responses).toBe('https://api.kimi.com/coding/v1')

    // Coding official responses URL -> switch to PAYG -> replaced with PAYG default
    vm.apiBaseUrls.responses = 'https://api.kimi.ai/coding'
    await modeSelect.setValue('payg')
    await flushPromises()
    expect(vm.apiBaseUrls.responses).toBe('https://api.moonshot.cn')

    // PAYG default responses URL -> switch to Coding -> replaced with Coding default
    await modeSelect.setValue('coding')
    await flushPromises()
    expect(vm.apiBaseUrls.responses).toBe('https://api.kimi.com/coding/v1')

    // Custom proxy responses URL -> preserved across both mode switches
    vm.apiBaseUrls.responses = 'https://my-responses-proxy.example.com/v1'
    await modeSelect.setValue('payg')
    await flushPromises()
    expect(vm.apiBaseUrls.responses).toBe('https://my-responses-proxy.example.com/v1')
    await modeSelect.setValue('coding')
    await flushPromises()
    expect(vm.apiBaseUrls.responses).toBe('https://my-responses-proxy.example.com/v1')
  })

  it('replaces official apiBaseUrls.responses URLs on mode switch while keeping empty and custom proxies intact in EditAccountModal', async () => {
    const payg = mountEdit('payg', 'kimi')
    await flushPromises()
    const paygSelect = payg.wrapper.get('select[name="account_mode"]')

    // Empty responses stays empty on switch (does not implicitly enable native responses)
    expect(payg.vm.apiBaseUrls.responses).toBe('')
    await paygSelect.setValue('coding')
    await flushPromises()
    expect(payg.vm.apiBaseUrls.responses).toBe('')
    await paygSelect.setValue('payg')
    await flushPromises()
    expect(payg.vm.apiBaseUrls.responses).toBe('')

    // PAYG official responses URL -> switch to Coding -> replaced with Coding default
    payg.vm.apiBaseUrls.responses = 'https://api.moonshot.cn/v1'
    await paygSelect.setValue('coding')
    await flushPromises()
    expect(payg.vm.apiBaseUrls.responses).toBe('https://api.kimi.com/coding/v1')

    // Coding official responses URL -> switch to PAYG -> replaced with PAYG default
    payg.vm.apiBaseUrls.responses = 'https://api.kimi.com/coding/v1'
    await paygSelect.setValue('payg')
    await flushPromises()
    expect(payg.vm.apiBaseUrls.responses).toBe('https://api.moonshot.cn')

    // Custom proxy responses URL -> preserved across both mode switches
    payg.vm.apiBaseUrls.responses = 'https://my-responses-proxy.example.com/v1'
    await paygSelect.setValue('coding')
    await flushPromises()
    expect(payg.vm.apiBaseUrls.responses).toBe('https://my-responses-proxy.example.com/v1')
    await paygSelect.setValue('payg')
    await flushPromises()
    expect(payg.vm.apiBaseUrls.responses).toBe('https://my-responses-proxy.example.com/v1')
  })
})
