import { flushPromises, shallowMount } from '@vue/test-utils'
import { reactive, h, defineComponent } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import { createPinia, setActivePinia } from 'pinia'
import SettingsView from '../SettingsView.vue'
import en from '@/i18n/locales/en'
import type { DefaultSubscriptionSetting } from '@/api/admin/settings'

const mocks = vi.hoisted(() => ({
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  getAll: vi.fn(),
  getWebSearchEmulationConfig: vi.fn(),
  getAdminApiKey: vi.fn(),
  getOverloadCooldownSettings: vi.fn(),
  getRateLimit429CooldownSettings: vi.fn(),
  getPanelRateLimitSettings: vi.fn(),
  getStreamTimeoutSettings: vi.fn(),
  getRectifierSettings: vi.fn(),
  getBetaPolicySettings: vi.fn(),
  getProviders: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
  fetchPublicSettings: vi.fn(),
  fetchAdminSettings: vi.fn()
}))
const auth = reactive({ runModePending: false, isSimpleMode: false })
vi.mock('@/api', () => ({
  adminAPI: {
    settings: {
      getSettings: mocks.getSettings,
      updateSettings: mocks.updateSettings,
      getWebSearchEmulationConfig: mocks.getWebSearchEmulationConfig,
      getAdminApiKey: mocks.getAdminApiKey,
      getOverloadCooldownSettings: mocks.getOverloadCooldownSettings,
      getRateLimit429CooldownSettings: mocks.getRateLimit429CooldownSettings,
      getPanelRateLimitSettings: mocks.getPanelRateLimitSettings,
      getStreamTimeoutSettings: mocks.getStreamTimeoutSettings,
      getRectifierSettings: mocks.getRectifierSettings,
      getBetaPolicySettings: mocks.getBetaPolicySettings,
      getRegistrationEmailBlacklist: vi.fn().mockResolvedValue({ emails: [], max: 20000 })
    },
    groups: { getAll: mocks.getAll },
    proxies: { list: vi.fn().mockResolvedValue({ items: [] }) },
    payment: { getProviders: mocks.getProviders }
  }
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores', () => ({
  useAppStore: () => ({
    showError: mocks.showError,
    showSuccess: mocks.showSuccess,
    showWarning: vi.fn(),
    showInfo: vi.fn(),
    fetchPublicSettings: mocks.fetchPublicSettings
  })
}))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ fetch: mocks.fetchAdminSettings }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))
vi.mock('@/composables/useStepUp', () => ({ useStepUp: () => ({ run: vi.fn() }), isStepUpCancelled: () => false }))
vi.mock('@/utils/apiError', () => ({ extractApiErrorMessage: () => 'request failed', extractI18nErrorMessage: () => 'request failed' }))

const subscription = (id: number, name = `Subscription ${id}`) => ({
  id,
  name,
  description: null,
  platform: 'openai',
  status: 'active',
  sort_order: id,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  subscription_type: 'subscription',
  rate_multiplier: 1
})
const savedSettings = (defaults: DefaultSubscriptionSetting[] = []) => ({
  default_subscriptions: defaults,
  default_platform_quotas: {},
  account_scheduling_thresholds: {},
  registration_email_suffix_whitelist: [],
  table_page_size_options: [10, 20, 50, 100],
  login_agreement_documents: [],
  payment_enabled_types: [],
  custom_menu_items: [],
  custom_endpoints: [],
  openai_advanced_scheduler_enabled: false
})

const SelectStub = defineComponent({
  props: ['modelValue', 'options'],
  emits: ['update:modelValue'],
  setup(props, { emit, slots }) {
    return () => h('div', { class: 'select-stub', 'data-selected': String(props.modelValue ?? '') }, [
      h('span', { class: 'selected-label' }, (props.options as Array<{value: number; label: string}>).find(option => option.value === props.modelValue)?.label ?? ''),
      h('select', { onChange: (event: Event) => emit('update:modelValue', Number((event.target as HTMLSelectElement).value)) },
        (props.options as Array<{value: number; label: string}>).map(option => h('option', { value: option.value }, option.label))),
      slots.selected?.({ option: (props.options as Array<{value: number; label: string}>).find(option => option.value === props.modelValue) ?? null })
    ])
  }
})

async function mountSettings() {
  const wrapper = shallowMount(SettingsView, {
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', messages: { en }, missingWarn: false })],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        Select: SelectStub,
        'router-link': true
      }
    }
  })
  await flushPromises()
  await wrapper.find('#settings-tab-users').trigger('click')
  await flushPromises()
  return wrapper
}

function findAddDefaultButton(wrapper: ReturnType<typeof mountSettings>) {
  return wrapper.findAll('button').find(button => button.text().toLowerCase().includes('add default subscription'))
}

async function save(wrapper: ReturnType<typeof mountSettings>) {
  await wrapper.find('form').trigger('submit')
  await flushPromises()
}

describe('SettingsView default subscription candidates (AC86)', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.resetAllMocks()
    auth.runModePending = false
    auth.isSimpleMode = false
    mocks.getSettings.mockResolvedValue(savedSettings())
    mocks.updateSettings.mockImplementation(async (payload: { default_subscriptions: DefaultSubscriptionSetting[] }) => payload)
    mocks.getAll.mockResolvedValue([subscription(1)])
    mocks.getWebSearchEmulationConfig.mockResolvedValue({})
    mocks.getAdminApiKey.mockResolvedValue({})
    mocks.getOverloadCooldownSettings.mockResolvedValue({})
    mocks.getRateLimit429CooldownSettings.mockResolvedValue({})
    mocks.getPanelRateLimitSettings.mockResolvedValue({})
    mocks.getStreamTimeoutSettings.mockResolvedValue({})
    mocks.getRectifierSettings.mockResolvedValue({})
    mocks.getBetaPolicySettings.mockResolvedValue({})
    mocks.getProviders.mockResolvedValue([])
  })

  it('requests subscription candidates in simple mode and adds/saves the field-omitting response', async () => {
    auth.isSimpleMode = true
    const simpleCandidate = { ...subscription(7), subscription_type: undefined }
    delete (simpleCandidate as Partial<typeof simpleCandidate>).subscription_type
    mocks.getAll.mockResolvedValue([simpleCandidate, { ...simpleCandidate, id: 8, platform: 'composite' }])
    const wrapper = await mountSettings()

    expect(mocks.getAll).toHaveBeenCalledWith(undefined, { subscription_type: 'subscription' })
    await findAddDefaultButton(wrapper)?.trigger('click')
    await save(wrapper)
    expect(mocks.updateSettings).toHaveBeenCalledWith(expect.objectContaining({ default_subscriptions: [{ group_id: 7, validity_days: 30 }] }))
  })

  it('keeps standard-mode query and client-side subscription filtering', async () => {
    mocks.getAll.mockResolvedValue([subscription(1), { ...subscription(2), subscription_type: 'standard' }, { ...subscription(3), status: 'inactive' }])
    const wrapper = await mountSettings()

    expect(mocks.getAll).toHaveBeenCalledWith()
    await findAddDefaultButton(wrapper)?.trigger('click')
    await save(wrapper)
    expect(mocks.updateSettings).toHaveBeenCalledWith(expect.objectContaining({ default_subscriptions: [{ group_id: 1, validity_days: 30 }] }))
  })

  it('preserves and saves configured defaults across standard → simple → standard modes', async () => {
    const configured = [{ group_id: 41, validity_days: 14 }]
    mocks.getSettings.mockResolvedValue(savedSettings(configured))
    const wrapper = await mountSettings()
    expect(wrapper.find('.select-stub').attributes('data-selected')).toBe('41')
    expect(wrapper.find('.selected-label').text()).toContain('#41')
    auth.isSimpleMode = true
    await flushPromises()
    await save(wrapper)
    auth.isSimpleMode = false
    await flushPromises()
    await save(wrapper)
    expect(mocks.updateSettings).toHaveBeenNthCalledWith(1, expect.objectContaining({ default_subscriptions: configured }))
    expect(mocks.updateSettings).toHaveBeenNthCalledWith(2, expect.objectContaining({ default_subscriptions: configured }))
  })

  it('keeps existing defaults visible and saved when the candidate list is empty', async () => {
    mocks.getSettings.mockResolvedValue(savedSettings([{ group_id: 51, validity_days: 30 }]))
    mocks.getAll.mockResolvedValue([])
    const wrapper = await mountSettings()
    expect(wrapper.find('.select-stub').attributes('data-selected')).toBe('51')
    expect(wrapper.find('.selected-label').text()).toContain('#51')
    await save(wrapper)
    expect(mocks.updateSettings).toHaveBeenCalledWith(expect.objectContaining({ default_subscriptions: [{ group_id: 51, validity_days: 30 }] }))
  })

  it('keeps existing defaults visible and saved when candidate loading fails', async () => {
    mocks.getSettings.mockResolvedValue(savedSettings([{ group_id: 61, validity_days: 21 }]))
    mocks.getAll.mockRejectedValue(new Error('offline'))
    const wrapper = await mountSettings()
    expect(wrapper.find('.select-stub').attributes('data-selected')).toBe('61')
    expect(wrapper.find('.selected-label').text()).toContain('#61')
    await save(wrapper)
    expect(mocks.updateSettings).toHaveBeenCalledWith(expect.objectContaining({ default_subscriptions: [{ group_id: 61, validity_days: 21 }] }))
  })

  it('keeps a configured group ID that is absent from the current candidates', async () => {
    mocks.getSettings.mockResolvedValue(savedSettings([{ group_id: 71, validity_days: 10 }]))
    mocks.getAll.mockResolvedValue([subscription(72)])
    const wrapper = await mountSettings()
    expect(wrapper.find('.select-stub').attributes('data-selected')).toBe('71')
    expect(wrapper.find('.selected-label').text()).toContain('#71')
    await save(wrapper)
    expect(mocks.updateSettings).toHaveBeenCalledWith(expect.objectContaining({ default_subscriptions: [{ group_id: 71, validity_days: 10 }] }))
  })
})
