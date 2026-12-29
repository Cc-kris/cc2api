import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import SettingsView from '../SettingsView.vue'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'
import {
  formatOAuthSchedulingRateMultiplier,
  normalizeSchedulerOverrides,
  oauthSchedulingRateMultiplierValid,
  parseOAuthSchedulingRateMultiplier,
  schedulerOverrideKeys,
  schedulerOverridesValid,
  defaultSchedulerOverrides,
} from '@/utils/openaiSchedulerSettings'

const { getSettings, updateSettings, showError, showSuccess } = vi.hoisted(() => ({
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('@/api', () => ({
  adminAPI: {
    settings: new Proxy(
      {},
      {
        get: (_target, key) => {
          if (key === 'getSettings') return getSettings
          if (key === 'updateSettings') return updateSettings
          return vi.fn().mockResolvedValue({})
        },
      },
    ),
    groups: { getAll: vi.fn().mockResolvedValue([]) },
    proxies: { list: vi.fn().mockResolvedValue([]) },
    users: { getById: vi.fn(), list: vi.fn().mockResolvedValue([]) },
    payment: {
      getProviders: vi.fn().mockResolvedValue([]),
      updateProvider: vi.fn(),
      createProvider: vi.fn(),
      deleteProvider: vi.fn(),
    },
  },
}))
vi.mock('@/stores', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
    showWarning: vi.fn(),
    showInfo: vi.fn(),
    fetchPublicSettings: vi.fn(),
  }),
}))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => ({ fetch: vi.fn() }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: vi.fn() }) }))
vi.mock('@/utils/apiError', () => ({
  extractApiErrorMessage: (_err: unknown, fallback?: string) => fallback || 'save-error',
}))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key,
    locale: { value: 'zh-CN' },
  }),
}))

const Toggle = defineComponent({
  props: { modelValue: Boolean },
  emits: ['update:modelValue'],
  setup(props, { emit, attrs }) {
    return () =>
      h('input', {
        ...attrs,
        type: 'checkbox',
        checked: props.modelValue,
        onChange: (e: Event) => emit('update:modelValue', (e.target as HTMLInputElement).checked),
      })
  },
})

const stubs = {
  AppLayout: { template: '<div><slot /></div>' },
  Toggle,
  Select: true,
  Icon: true,
  ConfirmDialog: true,
  PaymentProviderList: true,
  PaymentProviderDialog: true,
  GroupBadge: true,
  GroupOptionItem: true,
  ProxySelector: true,
  ImageUpload: true,
  BackupSettings: true,
  AdminAccessKeysSettings: true,
  RegistrationEmailBlacklistEditor: true,
  TotpStepUpDialog: true,
}

function mountSettingsView() {
  return mount(SettingsView, { global: { stubs } })
}

describe('openaiSchedulerSettings upstream cost helpers', () => {
  it('registers upstream cost override key and validates nonnegative finite weights', () => {
    expect(schedulerOverrideKeys).toContain('openai_advanced_scheduler_weight_upstream_cost')
    const values = defaultSchedulerOverrides()
    expect(values.openai_advanced_scheduler_weight_upstream_cost).toBe('')
    expect(schedulerOverridesValid(values)).toBe(true)

    values.openai_advanced_scheduler_weight_upstream_cost = '0'
    expect(schedulerOverridesValid(values)).toBe(true)
    values.openai_advanced_scheduler_weight_upstream_cost = '0.25'
    expect(schedulerOverridesValid(values)).toBe(true)
    values.openai_advanced_scheduler_weight_upstream_cost = '-0.1'
    expect(schedulerOverridesValid(values)).toBe(false)
    values.openai_advanced_scheduler_weight_upstream_cost = 'NaN'
    expect(schedulerOverridesValid(values)).toBe(false)
    values.openai_advanced_scheduler_weight_upstream_cost = 'Infinity'
    expect(schedulerOverridesValid(values)).toBe(false)
    values.openai_advanced_scheduler_weight_upstream_cost = 'abc'
    expect(schedulerOverridesValid(values)).toBe(false)
    values.openai_advanced_scheduler_weight_upstream_cost = '   '
    expect(schedulerOverridesValid(values)).toBe(true)
    expect(normalizeSchedulerOverrides(values).openai_advanced_scheduler_weight_upstream_cost).toBe('')

    // Vue v-model on input[type="number"] coerces numeric entries to number values.
    const numericValues: Record<string, string | number> = {
      ...defaultSchedulerOverrides(),
      openai_advanced_scheduler_weight_upstream_cost: 0.35,
    }
    expect(schedulerOverridesValid(numericValues)).toBe(true)
    expect(normalizeSchedulerOverrides(numericValues).openai_advanced_scheduler_weight_upstream_cost).toBe('0.35')
    numericValues.openai_advanced_scheduler_weight_upstream_cost = -0.2
    expect(schedulerOverridesValid(numericValues)).toBe(false)
  })

  it('parses and formats OAuth scheduling rate multiplier preserving explicit zero', () => {
    expect(parseOAuthSchedulingRateMultiplier(0)).toBe(0)
    expect(parseOAuthSchedulingRateMultiplier('0')).toBe(0)
    expect(parseOAuthSchedulingRateMultiplier('-0')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier('0.05')).toBe(0.05)
    expect(parseOAuthSchedulingRateMultiplier('1.5')).toBe(1.5)
    expect(parseOAuthSchedulingRateMultiplier('-1')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier(-0.01)).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier('NaN')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier('Infinity')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier('-Infinity')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier('abc')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier('')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier('   ')).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier(null)).toBeNull()
    expect(parseOAuthSchedulingRateMultiplier(undefined)).toBeNull()

    expect(oauthSchedulingRateMultiplierValid(0)).toBe(true)
    expect(oauthSchedulingRateMultiplierValid('0')).toBe(true)
    expect(oauthSchedulingRateMultiplierValid('0.05')).toBe(true)
    expect(oauthSchedulingRateMultiplierValid('')).toBe(true)
    expect(oauthSchedulingRateMultiplierValid('   ')).toBe(true)
    expect(oauthSchedulingRateMultiplierValid(null)).toBe(true)
    expect(oauthSchedulingRateMultiplierValid(undefined)).toBe(true)
    expect(oauthSchedulingRateMultiplierValid('-1')).toBe(false)
    expect(oauthSchedulingRateMultiplierValid('-0')).toBe(false)
    expect(oauthSchedulingRateMultiplierValid(-0.01)).toBe(false)
    expect(oauthSchedulingRateMultiplierValid('NaN')).toBe(false)
    expect(oauthSchedulingRateMultiplierValid('Infinity')).toBe(false)
    expect(oauthSchedulingRateMultiplierValid('abc')).toBe(false)

    // R36-01: strictly reject non-decimal syntax (hex, scientific notation, sign, incomplete decimals, overflow)
    for (const bad of ['0x10', '-1e-999', '1e2', '1E2', '+1', '0.', '.5', '1.2abc', '9'.repeat(400)]) {
      expect(parseOAuthSchedulingRateMultiplier(bad)).toBeNull()
      expect(oauthSchedulingRateMultiplierValid(bad)).toBe(false)
      expect(
        schedulerOverridesValid({
          ...defaultSchedulerOverrides(),
          openai_advanced_scheduler_weight_load: bad,
        }),
      ).toBe(false)
    }

    expect(formatOAuthSchedulingRateMultiplier(0)).toBe('0')
    expect(formatOAuthSchedulingRateMultiplier(0.05)).toBe('0.05')
    expect(formatOAuthSchedulingRateMultiplier(undefined)).toBe('1')
    expect(formatOAuthSchedulingRateMultiplier(null)).toBe('')
    expect(formatOAuthSchedulingRateMultiplier(-1)).toBe('1')
  })

  it('clearly states ranking-only semantics (never actual billing rate) in zh and en locales', () => {
    expect(zh.admin.settings.scheduling.upstreamRateBillingDisclaimer).toContain('选号排序偏好')
    expect(zh.admin.settings.scheduling.upstreamRateBillingDisclaimer).toContain('绝不改变实际计费倍率')
    expect(zh.admin.settings.scheduling.oauthSchedulingRateMultiplierHint).toContain('绝非实际计费倍率')
    expect(zh.admin.settings.scheduling.weightUpstreamCostHint).toContain('绝不改变实际计费倍率')

    expect(en.admin.settings.scheduling.upstreamRateBillingDisclaimer).toContain('ranking only')
    expect(en.admin.settings.scheduling.upstreamRateBillingDisclaimer).toContain('never change actual billing rates')
    expect(en.admin.settings.scheduling.oauthSchedulingRateMultiplierHint).toContain('never as an actual billing rate')
    expect(en.admin.settings.scheduling.weightUpstreamCostHint).toContain('never changes actual billing rates')
  })
})

describe('SettingsView OpenAI upstream rate preferences', () => {
  beforeEach(() => {
    showError.mockReset()
    showSuccess.mockReset()
    getSettings.mockReset()
    updateSettings.mockReset()
  })

  it('echoes all four upstream rate fields including read-only effective weight and disclaimer', async () => {
    getSettings.mockResolvedValueOnce({
      site_name: 'Sub2API Test',
      openai_advanced_scheduler_enabled: true,
      openai_low_upstream_rate_priority_enabled: true,
      openai_oauth_scheduling_rate_multiplier: 0.05,
      openai_advanced_scheduler_weight_upstream_cost: '0.2',
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
    })

    const wrapper = mountSettingsView()
    await flushPromises()

    expect(
      (wrapper.get('#openai_low_upstream_rate_priority_enabled').element as HTMLInputElement).checked,
    ).toBe(true)
    expect(
      (wrapper.get('#openai_oauth_scheduling_rate_multiplier').element as HTMLInputElement).value,
    ).toBe('0.05')
    expect(
      (wrapper.get('#openai_advanced_scheduler_weight_upstream_cost').element as HTMLInputElement).value,
    ).toBe('0.2')
    expect(wrapper.get('[data-testid="effective-weight-upstream-cost"]').text()).toContain(
      'admin.settings.scheduling.effectiveWeightUpstreamCost:{"value":"0.4"}',
    )
    expect(wrapper.get('[data-testid="upstream-rate-billing-disclaimer"]').text()).toContain(
      'admin.settings.scheduling.upstreamRateBillingDisclaimer',
    )
    expect(wrapper.find('[data-testid="low-upstream-rate-ignored-hint"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it('saves toggle, explicit 0 OAuth multiplier, and blank/numeric upstream cost weight without submitting read-only effective weight', async () => {
    getSettings.mockResolvedValueOnce({
      site_name: 'Sub2API Keep',
      openai_advanced_scheduler_enabled: true,
      openai_low_upstream_rate_priority_enabled: false,
      openai_oauth_scheduling_rate_multiplier: 0,
      openai_advanced_scheduler_weight_upstream_cost: '',
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
    })
    updateSettings.mockImplementationOnce(async (payload) => ({
      ...payload,
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
    }))

    const wrapper = mountSettingsView()
    await flushPromises()

    expect(
      (wrapper.get('#openai_oauth_scheduling_rate_multiplier').element as HTMLInputElement).value,
    ).toBe('0')

    await wrapper.get('#openai_low_upstream_rate_priority_enabled').setValue(true)
    await wrapper.get('#openai_oauth_scheduling_rate_multiplier').setValue('0')
    await wrapper.get('#openai_advanced_scheduler_weight_upstream_cost').setValue('')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(updateSettings).toHaveBeenCalledTimes(1)
    const firstPayload = updateSettings.mock.calls[0]?.[0] as Record<string, unknown>
    expect(firstPayload.site_name).toBe('Sub2API Keep')
    expect(firstPayload.openai_low_upstream_rate_priority_enabled).toBe(true)
    expect(firstPayload.openai_oauth_scheduling_rate_multiplier).toBe(0)
    expect(firstPayload.openai_advanced_scheduler_weight_upstream_cost).toBe('')
    expect(firstPayload).not.toHaveProperty('openai_advanced_scheduler_effective_weight_upstream_cost')

    updateSettings.mockImplementationOnce(async (payload) => ({
      ...payload,
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.35',
    }))
    await wrapper.get('#openai_advanced_scheduler_weight_upstream_cost').setValue('0.35')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(updateSettings).toHaveBeenCalledTimes(2)
    const secondPayload = updateSettings.mock.calls[1]?.[0] as Record<string, unknown>
    expect(secondPayload.openai_advanced_scheduler_weight_upstream_cost).toBe('0.35')
    expect(secondPayload).not.toHaveProperty('openai_advanced_scheduler_effective_weight_upstream_cost')
    expect(wrapper.get('[data-testid="effective-weight-upstream-cost"]').text()).toContain(
      'admin.settings.scheduling.effectiveWeightUpstreamCost:{"value":"0.35"}',
    )
    wrapper.unmount()
  })

  it('keeps legacy controls accessible when advanced scheduler is disabled and hides mutual-exclusion warning', async () => {
    getSettings.mockResolvedValueOnce({
      openai_advanced_scheduler_enabled: false,
      openai_low_upstream_rate_priority_enabled: false,
      openai_oauth_scheduling_rate_multiplier: 1,
      openai_advanced_scheduler_weight_upstream_cost: '',
      openai_advanced_scheduler_effective_weight_upstream_cost: '0',
    })

    const wrapper = mountSettingsView()
    await flushPromises()

    expect(wrapper.find('[data-testid="openai-upstream-rate-preferences"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="low-upstream-rate-ignored-hint"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('loads null OAuth multiplier as empty and preserves null when saving unrelated setting (P1-03)', async () => {
    getSettings.mockResolvedValueOnce({
      site_name: 'Before',
      openai_advanced_scheduler_enabled: true,
      openai_low_upstream_rate_priority_enabled: false,
      openai_oauth_scheduling_rate_multiplier: null,
      openai_advanced_scheduler_weight_upstream_cost: '',
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
    })
    updateSettings.mockImplementationOnce(async (payload) => ({
      ...payload,
      openai_oauth_scheduling_rate_multiplier: null,
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
    }))

    const wrapper = mountSettingsView()
    await flushPromises()

    const oauthInput = wrapper.get<HTMLInputElement>('#openai_oauth_scheduling_rate_multiplier')
    expect(oauthInput.element.value).toBe('')

    // Modify an unrelated field only and save.
    const siteNameInput = wrapper.find('input[name="site_name"], #site_name')
    if (siteNameInput.exists()) {
      await siteNameInput.setValue('After')
    }
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(updateSettings).toHaveBeenCalledTimes(1)
    const payload = updateSettings.mock.calls[0]?.[0] as Record<string, unknown>
    expect(payload.openai_oauth_scheduling_rate_multiplier).toBeNull()
    expect(oauthInput.element.value).toBe('')
    wrapper.unmount()
  })

  it('blocks save for negative OAuth multiplier or negative upstream cost weight, and clears override with empty string', async () => {
    getSettings.mockResolvedValueOnce({
      openai_advanced_scheduler_enabled: true,
      openai_low_upstream_rate_priority_enabled: false,
      openai_oauth_scheduling_rate_multiplier: 1,
      openai_advanced_scheduler_weight_upstream_cost: '',
      openai_advanced_scheduler_effective_weight_upstream_cost: '0',
    })
    updateSettings.mockImplementationOnce(async (payload) => ({
      ...payload,
      openai_advanced_scheduler_effective_weight_upstream_cost: '0',
    }))

    const wrapper = mountSettingsView()
    await flushPromises()

    await wrapper.get('#openai_oauth_scheduling_rate_multiplier').setValue('-1')
    expect(wrapper.find('[data-testid="oauth-rate-multiplier-error"]').exists()).toBe(true)
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateSettings).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith(
      'admin.settings.scheduling.oauthSchedulingRateMultiplierInvalid',
    )

    showError.mockReset()
    await wrapper.get('#openai_oauth_scheduling_rate_multiplier').setValue('')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledTimes(1)
    expect((updateSettings.mock.calls[0]?.[0] as Record<string, unknown>).openai_oauth_scheduling_rate_multiplier).toBeNull()

    updateSettings.mockClear()
    showError.mockReset()
    await wrapper.get('#openai_oauth_scheduling_rate_multiplier').setValue('0.5')
    await wrapper.get('#openai_advanced_scheduler_weight_upstream_cost').setValue('-0.2')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateSettings).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledWith('admin.settings.scheduling.schedulerInvalid')
    expect(wrapper.find('[data-testid="scheduler-overrides-error"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it.each(['NaN', 'Infinity', 'abc'])(
    'rejects non-numeric %s in upstream cost weight, other weight override, and OAuth multiplier without silently clearing to empty string',
    async (invalidInput) => {
      getSettings.mockResolvedValueOnce({
        openai_advanced_scheduler_enabled: true,
        openai_low_upstream_rate_priority_enabled: false,
        openai_oauth_scheduling_rate_multiplier: 1,
        openai_advanced_scheduler_weight_upstream_cost: '',
        openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
      })

      const wrapper = mountSettingsView()
      await flushPromises()

      const upstreamWeightInput = wrapper.get('#openai_advanced_scheduler_weight_upstream_cost')
      expect(upstreamWeightInput.attributes('type')).toBe('text')
      expect(upstreamWeightInput.attributes('inputmode')).toBe('decimal')
      await upstreamWeightInput.setValue(invalidInput)
      expect((upstreamWeightInput.element as HTMLInputElement).value).toBe(invalidInput)
      expect(upstreamWeightInput.attributes('aria-invalid')).toBe('true')
      expect(wrapper.find('[data-testid="scheduler-overrides-error"]').exists()).toBe(true)
      await wrapper.find('form').trigger('submit.prevent')
      await flushPromises()
      expect(updateSettings).not.toHaveBeenCalled()
      expect(showError).toHaveBeenCalledWith('admin.settings.scheduling.schedulerInvalid')

      showError.mockReset()
      await upstreamWeightInput.setValue('')
      const loadWeightInput = wrapper.get('#openai_advanced_scheduler_weight_load')
      expect(loadWeightInput.attributes('type')).toBe('text')
      expect(loadWeightInput.attributes('inputmode')).toBe('decimal')
      await loadWeightInput.setValue(invalidInput)
      expect((loadWeightInput.element as HTMLInputElement).value).toBe(invalidInput)
      expect(loadWeightInput.attributes('aria-invalid')).toBe('true')
      await wrapper.find('form').trigger('submit.prevent')
      await flushPromises()
      expect(updateSettings).not.toHaveBeenCalled()
      expect(showError).toHaveBeenCalledWith('admin.settings.scheduling.schedulerInvalid')

      showError.mockReset()
      await loadWeightInput.setValue('')
      const oauthMultiplierInput = wrapper.get('#openai_oauth_scheduling_rate_multiplier')
      expect(oauthMultiplierInput.attributes('type')).toBe('text')
      expect(oauthMultiplierInput.attributes('inputmode')).toBe('decimal')
      await oauthMultiplierInput.setValue(invalidInput)
      expect((oauthMultiplierInput.element as HTMLInputElement).value).toBe(invalidInput)
      expect(oauthMultiplierInput.attributes('aria-invalid')).toBe('true')
      expect(wrapper.find('[data-testid="oauth-rate-multiplier-error"]').exists()).toBe(true)
      await wrapper.find('form').trigger('submit.prevent')
      await flushPromises()
      expect(updateSettings).not.toHaveBeenCalled()
      expect(showError).toHaveBeenCalledWith(
        'admin.settings.scheduling.oauthSchedulingRateMultiplierInvalid',
      )
      wrapper.unmount()
    },
  )

  it('treats whitespace-only OAuth multiplier as cleared (null) and normalizes whitespace-only upstream cost weight to inherit YAML', async () => {
    getSettings.mockResolvedValueOnce({
      openai_advanced_scheduler_enabled: true,
      openai_low_upstream_rate_priority_enabled: false,
      openai_oauth_scheduling_rate_multiplier: 1,
      openai_advanced_scheduler_weight_upstream_cost: '0.2',
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
    })
    updateSettings.mockImplementation(async (payload) => ({
      ...payload,
      openai_advanced_scheduler_effective_weight_upstream_cost: '0.4',
    }))

    const wrapper = mountSettingsView()
    await flushPromises()

    await wrapper.get('#openai_oauth_scheduling_rate_multiplier').setValue('   ')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledTimes(1)
    expect((updateSettings.mock.calls[0]?.[0] as Record<string, unknown>).openai_oauth_scheduling_rate_multiplier).toBeNull()

    await wrapper.get('#openai_oauth_scheduling_rate_multiplier').setValue('0')
    await wrapper.get('#openai_advanced_scheduler_weight_upstream_cost').setValue('   ')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()
    expect(updateSettings).toHaveBeenCalledTimes(2)
    const payload = updateSettings.mock.calls[1]?.[0] as Record<string, unknown>
    expect(payload.openai_oauth_scheduling_rate_multiplier).toBe(0)
    expect(payload.openai_advanced_scheduler_weight_upstream_cost).toBe('')
    wrapper.unmount()
  })

  it('surfaces error notification when saving upstream rate preferences fails', async () => {
    getSettings.mockResolvedValueOnce({
      openai_advanced_scheduler_enabled: false,
      openai_low_upstream_rate_priority_enabled: false,
      openai_oauth_scheduling_rate_multiplier: 1,
      openai_advanced_scheduler_weight_upstream_cost: '',
      openai_advanced_scheduler_effective_weight_upstream_cost: '0',
    })
    updateSettings.mockRejectedValueOnce(new Error('400 bad request'))

    const wrapper = mountSettingsView()
    await flushPromises()

    await wrapper.get('#openai_low_upstream_rate_priority_enabled').setValue(true)
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(updateSettings).toHaveBeenCalledTimes(1)
    expect(showError).toHaveBeenCalled()
    expect(showSuccess).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
