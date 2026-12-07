import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import SettingsView from '../SettingsView.vue'

const getSettings = vi.fn(); const updateSettings = vi.fn(); const getXSearchPrice = vi.fn(); const updateXSearchPrice = vi.fn()
vi.mock('@/api', () => ({ adminAPI: { settings: new Proxy({}, { get: (_t, key) => ({ getSettings, updateSettings, getXSearchPrice, updateXSearchPrice } as Record<string, unknown>)[String(key)] ?? vi.fn().mockResolvedValue({}) }), groups: { getAll: vi.fn().mockResolvedValue([]) }, proxies: { list: vi.fn().mockResolvedValue([]) }, users: { getById: vi.fn(), list: vi.fn().mockResolvedValue([]) }, payment: { getProviders: vi.fn().mockResolvedValue([]), updateProvider: vi.fn(), createProvider: vi.fn(), deleteProvider: vi.fn() } } }))
vi.mock('@/stores', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showWarning: vi.fn(), showInfo: vi.fn(), fetchPublicSettings: vi.fn() }) })); vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ fetch: vi.fn() }) })); vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) })); vi.mock('@/utils/apiError', () => ({ extractApiErrorMessage: () => 'error' })); vi.mock('vue-i18n', async (importOriginal) => ({ ...(await importOriginal()), useI18n: () => ({ t: (key: string) => key, locale: { value: 'zh-CN' } }) }))
const Toggle = defineComponent({ props: { modelValue: Boolean }, emits: ['update:modelValue'], setup(props, { emit, attrs }) { return () => h('input', { ...attrs, type: 'checkbox', checked: props.modelValue, onChange: (e: Event) => emit('update:modelValue', (e.target as HTMLInputElement).checked) }) } })
const stubs = { AppLayout: { template: '<div><slot /></div>' }, Toggle, Select: true, Icon: true, ConfirmDialog: true, PaymentProviderList: true, PaymentProviderDialog: true, GroupBadge: true, GroupOptionItem: true, ProxySelector: true, ImageUpload: true, BackupSettings: true, AdminAccessKeysSettings: true, RegistrationEmailBlacklistEditor: true, TotpStepUpDialog: true }
describe('SettingsView retired global search price', () => {
  beforeEach(() => {
    getSettings.mockReset().mockResolvedValue({})
    updateSettings.mockReset().mockImplementation(async (payload) => payload)
    getXSearchPrice.mockReset().mockRejectedValue(new Error('404'))
    updateXSearchPrice.mockReset().mockRejectedValue(new Error('404'))
  })

  it('loads and saves other settings without using the retired endpoint', async () => {
    const wrapper = mount(SettingsView, { global: { stubs } })
    await flushPromises()
    expect(wrapper.find('#settings-x-search-price').exists()).toBe(false)
    expect(getXSearchPrice).not.toHaveBeenCalled()
    await wrapper.find('form').trigger('submit')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledTimes(1)
    expect(updateXSearchPrice).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
