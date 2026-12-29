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

const extractPlaceholders = (text: string): string[] =>
  Array.from(text.matchAll(/\{(\w+)\}/g)).map((m) => m[1]).sort()

beforeEach(() => {
  vi.clearAllMocks()
})

afterEach(() => {
  vi.useRealTimers()
})

describe('opencodeGoUsage utils', () => {
  it('strictly mirrors Go isOpenCodeGoBaseURL and rejects normalization/spoofing tricks', () => {
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go')).toBe(true)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go/')).toBe(true)
    expect(isOpenCodeGoBaseURL('https://opencode.ai/zen/go/v1')).toBe(true)
    expect(isOpenCodeGoBaseURL('https://opencode.ai:443/zen/go/v1/')).toBe(true)
    for (const invalid of [
      'https://opencode.ai/zen/v1',
      'https://opencode.ai/zen',
      'https://opencode.ai/a/../zen/go',
      'https://opencode.ai/%2e/zen/go',
      'https://@opencode.ai/zen/go',
      'https://user@opencode.ai/zen/go/v1',
      'https://opencode.ai:0443/zen/go/v1',
      'https://opencode.ai:/zen/go/v1',
      'https://opencode.ai:8443/zen/go/v1',
      'https:opencode.ai/zen/go/v1',
      'http://opencode.ai/zen/go/v1',
      'https://opencode.ai/zen/go/v1?foo=bar',
      'https://opencode.ai/zen/go/v1#frag',
    ]) {
      expect(isOpenCodeGoBaseURL(invalid), invalid).toBe(false)
    }
  })

  it('determines eligibility accurately for both full DTO and lite DTO (without credentials)', () => {
    // Lite DTO (no credentials): strictly trusts server-emitted opencode_go_usage.eligible
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'opencode_go', credentials: undefined }))).toBe(false)
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'opencode_go', credentials: undefined, opencode_go_usage: fullState({ eligible: true }) }))).toBe(true)
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'opencode_go', credentials: undefined, opencode_go_usage: fullState({ eligible: false }) }))).toBe(false)
    expect(isOpenCodeGoUsageAccount(makeAccount({ platform: 'openai', credentials: undefined, opencode_go_usage: fullState({ eligible: true }) }))).toBe(true)

    // Full DTO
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
  it('defaults to read-only (canManage=false) and exposes GET query button only', async () => {
    apiMocks.getOpenCodeGoUsage.mockResolvedValueOnce(fullState())
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount() },
      global: { plugins: [makeI18n('en')] },
    })
    expect(wrapper.find('[data-testid="opencode-go-refresh"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="opencode-go-auto-refresh-toggle"]').exists()).toBe(false)
    await wrapper.get('[data-testid="opencode-go-query"]').trigger('click')
    await flushPromises()
    expect(apiMocks.getOpenCodeGoUsage).toHaveBeenCalledWith(101, expect.any(AbortSignal))
    expect(wrapper.get('[data-testid="opencode-go-window-5h"]').text()).toContain('25%')
  })

  it('renders 5h/7d/1m windows with countdowns and toggles absolute reset time', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2030-01-15T00:00:00Z'))
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ opencode_go_usage: fullState() }), canManage: true },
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

  it('displays 403 forbidden hint simultaneously with subsequent 429 or toggle errors while keeping windows', async () => {
    const base = fullState()
    const forbiddenState: OpenCodeGoUsageState = {
      ...base,
      snapshot: { ...base.snapshot!, status: 'failed', http_status: 403, last_error: 'forbidden' },
    }
    apiMocks.refreshOpenCodeGoUsage.mockRejectedValueOnce({
      status: 429,
      reason: 'OPENCODE_GO_USAGE_REFRESH_RATE_LIMITED',
      metadata: { retry_after_seconds: '19' },
    })
    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ opencode_go_usage: forbiddenState }), canManage: true },
      global: { plugins: [makeI18n('en')] },
    })
    await wrapper.get('[data-testid="opencode-go-refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-forbidden-hint"]').text()).toContain('keeping the last known windows')
    expect(wrapper.get('[data-testid="opencode-go-error"]').text()).toBe('Manual refresh is rate-limited; retry in 19s.')
    expect(wrapper.get('[data-testid="opencode-go-window-5h"]').text()).toContain('25%')

    apiMocks.setOpenCodeGoUsageAutoRefresh.mockRejectedValueOnce(new Error('toggle failed'))
    await wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').setValue(true)
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-forbidden-hint"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="opencode-go-error"]').exists()).toBe(true)
  })

  it('ignores stale out-of-order refresh replies superseded by a newer toggle', async () => {
    let resolveRefresh!: (v: OpenCodeGoUsageState) => void
    let resolveToggle!: (v: OpenCodeGoUsageState) => void
    apiMocks.refreshOpenCodeGoUsage.mockReturnValueOnce(new Promise((r) => { resolveRefresh = r }))
    apiMocks.setOpenCodeGoUsageAutoRefresh.mockReturnValueOnce(new Promise((r) => { resolveToggle = r }))

    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ opencode_go_usage: fullState({ auto_refresh_enabled: false }) }), canManage: true },
      global: { plugins: [makeI18n('en')] },
    })

    await wrapper.get('[data-testid="opencode-go-refresh"]').trigger('click')
    await wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').setValue(true)
    resolveToggle(fullState({ auto_refresh_enabled: true }))
    await flushPromises()
    resolveRefresh(fullState({ auto_refresh_enabled: false }))
    await flushPromises()

    expect((wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').element as HTMLInputElement).checked).toBe(true)
    expect(wrapper.emitted('group-state-changed')).toHaveLength(1)
  })

  it('does not let stale refresh/toggle finally blocks clear newer loading or toggling states', async () => {
    // Part 1: same account — refresh finishes while toggle is still pending
    let resolveRefresh!: (v: OpenCodeGoUsageState) => void
    let resolveToggle!: (v: OpenCodeGoUsageState) => void
    apiMocks.refreshOpenCodeGoUsage.mockReturnValueOnce(new Promise((r) => { resolveRefresh = r }))
    apiMocks.setOpenCodeGoUsageAutoRefresh.mockReturnValueOnce(new Promise((r) => { resolveToggle = r }))

    const wrapper = mount(OpenCodeGoUsageCell, {
      props: { account: makeAccount({ id: 101, opencode_go_usage: fullState({ account_id: 101, auto_refresh_enabled: false }) }), canManage: true },
      global: { plugins: [makeI18n('en')] },
    })

    await wrapper.get('[data-testid="opencode-go-refresh"]').trigger('click')
    await wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').setValue(true)
    expect(wrapper.get('[data-testid="opencode-go-refresh"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').attributes('disabled')).toBeDefined()

    // Old refresh resolves first — must clear refreshing only, NOT toggling
    resolveRefresh(fullState({ account_id: 101, auto_refresh_enabled: false }))
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-refresh"]').attributes('disabled')).toBeUndefined()
    expect(wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').attributes('disabled')).toBeDefined()

    resolveToggle(fullState({ account_id: 101, auto_refresh_enabled: true }))
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').attributes('disabled')).toBeUndefined()
    expect((wrapper.get('[data-testid="opencode-go-auto-refresh-toggle"]').element as HTMLInputElement).checked).toBe(true)

    // Part 2: account switch — old refresh/toggle for 101 must not clear 102's pending state
    let resolveOldRefresh!: (v: OpenCodeGoUsageState) => void
    let resolveNewRefresh!: (v: OpenCodeGoUsageState) => void
    apiMocks.refreshOpenCodeGoUsage
      .mockReturnValueOnce(new Promise((r) => { resolveOldRefresh = r }))
      .mockReturnValueOnce(new Promise((r) => { resolveNewRefresh = r }))

    await wrapper.get('[data-testid="opencode-go-refresh"]').trigger('click')
    await wrapper.setProps({ account: makeAccount({ id: 202, opencode_go_usage: fullState({ account_id: 202 }) }) })
    await wrapper.get('[data-testid="opencode-go-refresh"]').trigger('click')
    expect(wrapper.get('[data-testid="opencode-go-refresh"]').attributes('disabled')).toBeDefined()

    resolveOldRefresh(fullState({ account_id: 101 }))
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-refresh"]').attributes('disabled')).toBeDefined()

    resolveNewRefresh(fullState({ account_id: 202 }))
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-refresh"]').attributes('disabled')).toBeUndefined()
  })

  it('renders OpenCodeGoUsageCell exclusively inside AccountUsageCell for Go, forwards group-state-changed, and skips Zen', async () => {
    apiMocks.refreshOpenCodeGoUsage.mockResolvedValueOnce(fullState({ account_id: 101 }))
    const goWrapper = mount(AccountUsageCell, {
      props: {
        account: makeAccount({ platform: 'opencode_go', credentials: { account_mode: 'go' }, opencode_go_usage: fullState() }),
        canManageOpenCodeGo: true,
      },
      global: { plugins: [makeI18n('en')] },
    })
    expect(goWrapper.find('[data-testid="opencode-go-usage-cell"]').exists()).toBe(true)
    await goWrapper.get('[data-testid="opencode-go-refresh"]').trigger('click')
    await flushPromises()
    expect(goWrapper.emitted('group-state-changed')).toHaveLength(1)
    expect(goWrapper.emitted('group-state-changed')?.[0]?.[0]).toMatchObject({ id: 101 })

    const zenWrapper = mount(AccountUsageCell, {
      props: { account: makeAccount({ platform: 'opencode_go', credentials: { account_mode: 'zen' } }) },
      global: { plugins: [makeI18n('en')] },
    })
    expect(zenWrapper.find('[data-testid="opencode-go-usage-cell"]').exists()).toBe(false)
  })
})

describe('OpenCodeGoUsageSettingsModal', () => {
  it('disables save when initial GET fails and allows retrying', async () => {
    apiMocks.getOpenCodeGoUsageSettings.mockRejectedValueOnce(new Error('load failed'))
    const wrapper = mount(OpenCodeGoUsageSettingsModal, {
      props: { show: true },
      global: { plugins: [makeI18n('en')] },
    })
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-settings-load-error"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="opencode-go-settings-save"]').attributes('disabled')).toBeDefined()

    apiMocks.getOpenCodeGoUsageSettings.mockResolvedValueOnce({ enabled: true, interval_minutes: 30, debounce_minutes: 2 })
    await wrapper.get('[data-testid="opencode-go-settings-retry"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="opencode-go-settings-save"]').attributes('disabled')).toBeUndefined()
    expect((wrapper.get('[data-testid="opencode-go-settings-interval"]').element as HTMLInputElement).value).toBe('30')
  })

  it('ignores stale GET and late PUT responses across close/reopen', async () => {
    let resolveFirst!: (v: { enabled: boolean; interval_minutes: number; debounce_minutes: number }) => void
    let resolveSecond!: (v: { enabled: boolean; interval_minutes: number; debounce_minutes: number }) => void
    apiMocks.getOpenCodeGoUsageSettings
      .mockReturnValueOnce(new Promise((r) => { resolveFirst = r }))
      .mockReturnValueOnce(new Promise((r) => { resolveSecond = r }))

    const wrapper = mount(OpenCodeGoUsageSettingsModal, {
      props: { show: true },
      global: { plugins: [makeI18n('en')] },
    })
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    resolveSecond({ enabled: true, interval_minutes: 25, debounce_minutes: 2 })
    await flushPromises()
    resolveFirst({ enabled: false, interval_minutes: 99, debounce_minutes: 9 })
    await flushPromises()
    expect((wrapper.get('[data-testid="opencode-go-settings-interval"]').element as HTMLInputElement).value).toBe('25')
  })

  it('loads settings, rejects invalid debounce/interval, and saves valid values', async () => {
    apiMocks.getOpenCodeGoUsageSettings.mockResolvedValueOnce({ enabled: false, interval_minutes: 15, debounce_minutes: 1 })
    apiMocks.updateOpenCodeGoUsageSettings.mockResolvedValueOnce({ enabled: true, interval_minutes: 20, debounce_minutes: 3 })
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

describe('V11 i18n completeness and placeholder parity across all 5 locales', () => {
  it.each(Object.entries(locales))('%s defines complete keys and matching placeholders', (_locale, catalog) => {
    const enGo = en.admin.accounts.opencodeGo as Record<string, string>
    const locGo = catalog.admin.accounts.opencodeGo as Record<string, string>
    expect(Object.keys(locGo).sort()).toEqual(Object.keys(enGo).sort())
    for (const [k, v] of Object.entries(enGo)) {
      expect(extractPlaceholders(locGo[k]), `opencodeGo.${k}`).toEqual(extractPlaceholders(v))
    }
    expect(Object.keys(catalog.admin.accounts.protocolRules).sort()).toEqual(
      Object.keys(en.admin.accounts.protocolRules).sort(),
    )
    expect(Object.keys(catalog.admin.accounts.protocolRules.errors).sort()).toEqual(
      Object.keys(en.admin.accounts.protocolRules.errors).sort(),
    )
    for (const p of ['minimax', 'command_code', 'cline', 'typesafe', 'opencode_go'] as const) {
      expect(catalog.admin.groups.platforms[p], `admin.groups.platforms.${p}`).toBeTruthy()
    }
    expect(catalog.monitorCommon.providers.minimax).toBeTruthy()
    expect(catalog.monitorCommon.providers.opencode_go).toBeTruthy()
    expect(catalog.admin.accounts.deepseekResponsesEndpointRequired).toBeTruthy()
  })
})
