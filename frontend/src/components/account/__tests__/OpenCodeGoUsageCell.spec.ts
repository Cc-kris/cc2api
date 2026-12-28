import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import type { Account, OpenCodeGoUsageState } from '@/types'
import {
  isForbiddenOpenCodeGoSnapshot,
  isOpenCodeGoBaseURL,
  isOpenCodeGoUsageAccount,
  validateOpenCodeGoUsageSettings,
} from '@/utils/opencodeGoUsage'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import de from '@/i18n/locales/de'
import fr from '@/i18n/locales/fr'
import ru from '@/i18n/locales/ru'

const apiMocks = vi.hoisted(() => ({
  getOpenCodeGoUsage: vi.fn(),
  setOpenCodeGoUsageAutoRefresh: vi.fn(),
  refreshOpenCodeGoUsage: vi.fn(),
  getOpenCodeGoUsageSettings: vi.fn(),
  updateOpenCodeGoUsageSettings: vi.fn(),
}))
const showSuccess = vi.hoisted(() => vi.fn())
const showError = vi.hoisted(() => vi.fn())

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: apiMocks,
  },
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError }),
}))
vi.mock('@/components/common/BaseDialog.vue', () => ({
  default: {
    name: 'BaseDialog',
    props: ['show', 'title', 'width'],
    template: '<div v-if="show"><slot /><slot name="footer" /></div>',
  },
}))

import OpenCodeGoUsageCell from '../OpenCodeGoUsageCell.vue'
import OpenCodeGoUsageSettingsModal from '@/components/admin/account/OpenCodeGoUsageSettingsModal.vue'
import AccountUsageCell from '../AccountUsageCell.vue'

const locales = { en, zh, de, fr, ru }
const makeI18n = (locale: keyof typeof locales = 'en') =>
  createI18n({ legacy: false, locale, messages: { [locale]: locales[locale] } })

const makeAccount = (overrides: Partial<Account> = {}): Account => ({
  id: 101,
  name: 'OpenCode Go Acc',
  platform: 'opencode_go',
  type: 'apikey',
  credentials: { account_mode: 'go' },
  status: 'active',
  schedulable: true,
  concurrency: 1,
  priority: 1,
  proxy_id: null,
  expires_at: null,
  auto_pause_on_expired: false,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  rate_limited_at: null,
  rate_limit_reset_at: null,
  overload_until: null,
  temp_unschedulable_until: null,
  temp_unschedulable_reason: null,
  session_window_start: null,
  session_window_end: null,
  session_window_status: null,
  ...overrides,
} as Account)

const fullState = (overrides: Partial<OpenCodeGoUsageState> = {}): OpenCodeGoUsageState => ({
  account_id: 101,
  eligible: true,
  auto_refresh_enabled: false,
  snapshot: {
    status: 'ok',
    fetched_at: '2030-01-15T00:00:00Z',
    last_attempt_at: '2030-01-15T00:00:00Z',
    next_refresh_at: '2030-01-15T00:15:00Z',
    data: {
      rolling: { status: 'ok', percent: 25, resets_at: '2030-01-15T02:35:00Z' },
      weekly: { status: 'ok', percent: 60, resets_at: '2030-01-17T03:00:00Z' },
      monthly: { status: 'ok', percent: 82, resets_at: '2030-02-01T00:00:00Z' },
    },
  },
  ...overrides,
})

beforeEach(() => {
  vi.clearAllMocks()
})

afterEach(() => {
  vi.useRealTimers()
})

describe('opencodeGoUsage utils', () => {
  it('validates official OpenCode Go URLs strictly', () => {
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go')).toBe(true)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go/')).toBe(true)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go/v1')).toBe(true)
    expect(isOpenCodeGoBaseURL('https://opencode.ai:443/zen/go/v1/')).toBe(true)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/v1')).toBe(false)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen')).toBe(false)
    expect(isOpenCodeGoBaseURL('https://opencode.ai:8443/zen/go/v1')).toBe(false)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go/v1?foo=bar')).toBe(false)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go/v1#frag')).toBe(false)
    expect(isOpenCodeGoBaseURL('http://opencode.ai/zen/go/v1')).toBe(false)
    expect(isOpenCodeGoBaseURL('https://user@opencode.ai/zen/go/v1')).toBe(false)
  })

  it('determines OpenCode Go usage eligibility mirroring backend rules', () => {
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'opencode_go', credentials: { account_mode: 'go' } }))).toBe(true)
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'opencode_go', credentials: {} }))).toBe(true)
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'opencode_go', credentials: { account_mode: 'zen' } }))).toBe(false)
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'opencode_go', type: 'oauth' }))).toBe(false)
    for (const platform of ['openai', 'anthropic', 'kimi', 'zhipu', 'deepseek', 'minimax']) {
      expect(isOpenCodeGoUsageAccount(makeAccount({ platform, credentials: { base_url: 'https://opencode.ai/zen/go/v1' } }))).toBe(true)
      expect(isOpenCodeGoUsageAccount(makeAccount({ platform, credentials: { base_url: 'https://opencode.ai/zen/v1' } }))).toBe(false)
    }
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'cline', credentials: { base_url: 'https://opencode.ai/zen/go/v1' } }))).toBe(false)
  })

  it('validates settings constraints strictly', () => {
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 15, debounce_minutes: 1 })).toBeNull()
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 4, debounce_minutes: 1 })).toBe('intervalInvalid')
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 1441, debounce_minutes: 1 })).toBe('intervalInvalid')
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 15.5, debounce_minutes: 1 })).toBe('intervalInvalid')
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 15, debounce_minutes: 0 })).toBe('debounceInvalid')
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 15, debounce_minutes: 61 })).toBe('debounceInvalid')
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 15, debounce_minutes: 15 })).toBe('debounceMustBeLess')
    expect(validateOpenCodeGoUsageSettings({ interval_minutes: 10, debounce_minutes: 12 })).toBe('debounceMustBeLess')
  })

  it('detects neutral 403 forbidden snapshots', () => {
    expect(isForbiddenOpenCodeGoSnapshot({ status: 'failed', http_status: 403, last_attempt_at: '', next_refresh_at: '' })).toBe(true)
    expect(isForbiddenOpenCodeGoSnapshot({ status: 'failed', last_error: 'forbidden', last_attempt_at: '', next_refresh_at: '' })).toBe(true)
    expect(isForbiddenOpenCodeGoSnapshot({ status: 'unauthorized', http_status: 401, last_attempt_at: '', next_refresh_at: '' })).toBe(false)
  })
})

describe('OpenCodeGoUsageCell', () => {
  it('renders 5h/7d/1m windows with countdowns and toggles absolute reset time', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2030-01-15T00:00:00Z'))
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ opencode_go_usage: fullState() }) },
      global: { plugins: [makeI18n('en')] },
    })
    expect(wrapper.get('[data-testid="opencode-go-window-5h"]').text()).toContain('25%')
    expect(wrapper.get('[data-testid="opencode-go-window-7d"]').text()).toContain('60%')
    expect(wrapper.get('[data-testid="opencode-go-window-1m"]').text()).toContain('82%')
    const resetBtn = wrapper.get('[data-testid="opencode-go-window-5h"] button')
    expect(resetBtn.text()).toBe('2h 35m')
    await resetBtn.trigger('click')
    expect(resetBtn.attributes('aria-pressed')).toBe('true')
    expect(resetBtn.text()).not.toBe('2h 35m')
  })

  it('renders neutral 403 forbidden hint while preserving last known windows', () => {
    const base = fullState()
    const forbiddenState: OpenCodeGoUsageState = {
      ...base,
      snapshot: {
        ...base.snapshot!,
        status: 'failed',
        http_status: 403,
        last_error: 'forbidden',
      },
    }
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ opencode_go_usage: forbiddenState }) },
      global: { plugins: [makeI18n('en')] },
    })
    expect(wrapper.get('[data-testid="opencode-go-forbidden"]').text()).toBe('403 Forbidden')
    expect(wrapper.get('[data-testid="opencode-go-forbidden-hint"]').text()).toContain('keeping the last known windows')
    expect(wrapper.find('[data-testid="opencode-go-unauthorized"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="opencode-go-window-5h"]').text()).toContain('25%')
    expect(wrapper.get('[data-testid="opencode-go-window-7d"]').text()).toContain('60%')
    expect(wrapper.get('[data-testid="opencode-go-window-1m"]').text()).toContain('82%')
  })

  it('toggles auto-refresh and rolls back on failure', async () => {
    const nextState = fullState({ auto_refresh_enabled: true })
    apiMocks.setOpenCodeGoUsageAutoRefresh.mockResolvedValueOnce(nextState)
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ opencode_go_usage: fullState({ auto_refresh_enabled: false }) }) },
      global: { plugins: [makeI18n('en')] },
    })
    const toggle = wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]')
    await toggle.setValue(true)
    await flushPromises()
    expect(apiMocks.setOpenCodeGoUsageAutoRefresh).toHaveBeenCalledWith(101, true)
    expect(wrapper.emitted('account-updated')?.[0]).toEqual([expect.objectContaining({ opencode_go_usage: nextState })])

    apiMocks.setOpenCodeGoUsageAutoRefresh.mockRejectedValueOnce(new Error('network error'))
    await toggle.setValue(false)
    await flushPromises()
    expect((toggle.element as HTMLInputElement).checked).toBe(true)
    expect(wrapper.get('[data-testid="opencode-go-error"]').exists()).toBe(true)
  })

  it('handles manual refresh 30s rate-limit error message', async () => {
    apiMocks.refreshOpenCodeGoUsage.mockRejectedValueOnce({
      status: 429,
      reason: 'OPENCODE_GO_USAGE_REFRESH_RATE_LIMITED',
      metadata: { retry_after_seconds: '19' },
    })
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ opencode_go_usage: fullState() }) },
      global: { plugins: [makeI18n('en')] },
    })
    await wrapper.get('[data-testid="opencode-go-refresh"]').trigger('click')
    await flushPromises()
    expect(apiMocks.refreshOpenCodeGoUsage).toHaveBeenCalledWith(101)
    expect(wrapper.get('[data-testid="opencode-go-error"]').text()).toBe('Manual refresh is rate-limited; retry in 19s.')
  })

  it('hides write controls when canManage is false and exposes read-only query', async () => {
    apiMocks.getOpenCodeGoUsage.mockResolvedValueOnce(fullState())
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount(), canManage: false },
      global: { plugins: [makeI18n('en')] },
    })
    expect(wrapper.find('[data-testid="opencode-go-refresh"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="opencode-go-auto-refresh-toggle"]').exists()).toBe(false)
    await wrapper.get('[data-testid="opencode-go-query"]').trigger('click')
    await flushPromises()
    expect(apiMocks.getOpenCodeGoUsage).toHaveBeenCalledWith(101, expect.any(AbortSignal))
    expect(wrapper.get('[data-testid="opencode-go-window-5h"]').text()).toContain('25%')
  })

  it('renders OpenCodeGoUsageCell exclusively inside AccountUsageCell for Go and skips Zen', () => {
    const goWrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ platform: 'opencode_go', credentials: { account_mode: 'go' }, opencode_go_usage: fullState() }) },
      global: { plugins: [makeI18n('en')] },
    })
    expect(goWrapper.find('[data-testid="opencode-go-usage-cell"]').exists()).toBe(true)

    const zenWrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ platform: 'opencode_go', credentials: { account_mode: 'zen' } }) },
      global: { plugins: [makeI18n('en')] },
    })
    expect(zenWrapper.find('[data-testid="opencode-go-usage-cell"]').exists()).toBe(false)
  })
})

describe('OpenCodeGoUsageSettingsModal', () => {
  it('loads settings, rejects invalid debounce/interval, and saves valid values', async () => {
    apiMocks.getOpenCodeGoUsageSettings.mockResolvedValueOnce({
      enabled: false,
      interval_minutes: 15,
      debounce_minutes: 1,
    })
    apiMocks.updateOpenCodeGoUsageSettings.mockResolvedValueOnce({
      enabled: true,
      interval_minutes: 20,
      debounce_minutes: 3,
    })
    const wrapper = mount(OpenCodeGoUsageSettingsModal, {
      props: { show: true },
      global: { plugins: [makeI18n('en')] },
    })
    await flushPromises()

    await wrapper.get('[data-testid="opencode-go-settings-debounce"]').setValue('15')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()
    expect(apiMocks.updateOpenCodeGoUsageSettings).not.toHaveBeenCalled()
    expect(wrapper.get('[data-testid="opencode-go-settings-error"]').text()).toBe('Quiet period must be strictly less than max wait interval.')

    await wrapper.get('[data-testid="opencode-go-settings-interval"]').setValue('4')
    await wrapper.get('[data-testid="opencode-go-settings-debounce"]').setValue('1')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()
    expect(apiMocks.updateOpenCodeGoUsageSettings).not.toHaveBeenCalled()
    expect(wrapper.get('[data-testid="opencode-go-settings-error"]').text()).toBe('Max wait interval must be an integer between 5 and 1440 minutes.')

    await wrapper.get('[data-testid="opencode-go-settings-enabled"]').setValue(true)
    await wrapper.get('[data-testid="opencode-go-settings-interval"]').setValue('20')
    await wrapper.get('[data-testid="opencode-go-settings-debounce"]').setValue('3')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()
    expect(apiMocks.updateOpenCodeGoUsageSettings).toHaveBeenCalledWith({
      enabled: true,
      interval_minutes: 20,
      debounce_minutes: 3,
    })
    expect(showSuccess).toHaveBeenCalledTimes(1)
  })
})

describe('OpenCode Go and V11 i18n parity across all 5 locales', () => {
  it.each(Object.entries(locales))('%s defines complete opencodeGo and provider keys', (_locale, catalog) => {
    expect(Object.keys(catalog.admin.accounts.opencodeGo).sort()).toEqual(
      Object.keys(en.admin.accounts.opencodeGo).sort(),
    )
    expect(Object.keys(catalog.admin.accounts.multiProtocol).sort()).toEqual(
      Object.keys(en.admin.accounts.multiProtocol).sort(),
    )
    expect(catalog.monitorCommon.providers.minimax).toBeTruthy()
    expect(catalog.monitorCommon.providers.opencode_go).toBeTruthy()
  })
})
