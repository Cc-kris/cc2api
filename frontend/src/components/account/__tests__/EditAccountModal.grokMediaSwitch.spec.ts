import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'

// Synthetic fixtures only. No login, no network.
const { update, getMedia, putMedia, showSuccess, showError, showWarning } = vi.hoisted(() => ({
  update: vi.fn(), getMedia: vi.fn(), putMedia: vi.fn(), showSuccess: vi.fn(), showError: vi.fn(), showWarning: vi.fn()
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess, showWarning, showInfo: vi.fn() })
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { update, getGrokMediaEligibility: getMedia, updateGrokMediaEligibility: putMedia },
  settings: {
    getSettings: vi.fn().mockResolvedValue({}),
    getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] })
  },
  tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) }
} }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string, params?: unknown) => (params ? `${key}|${JSON.stringify(params)}` : key) })
}))

import EditAccountModal from '../EditAccountModal.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const account = (id: number): Account => ({
  id, platform: 'grok', type: 'oauth', name: `Fixture ${id}`, status: 'active', notes: '',
  credentials: {}, extra: {}, proxy_id: null, concurrency: 1, priority: 1, rate_multiplier: 1,
  group_ids: [], expires_at: null, auto_pause_on_expired: false
} as Account)

const media = (id: number, mode = 'auto', reason = 'billing_unobserved') => ({
  account_id: id, mode, eligible: mode === 'enabled', reason
})

function mountModal(value = account(12)) {
  return mount(EditAccountModal, {
    props: { show: true, account: value, proxies: [], groups: [] },
    global: { stubs: {
      BaseDialog: defineComponent({ template: '<div><slot /><slot name="footer" /></div>' }),
      Select: true, Icon: true, ProxySelector: true, GroupSelector: true, ModelWhitelistSelector: true,
      // The catalog viewer fetches account details on mount; these cases exercise media eligibility only.
      GrokModelDiagnosticsPanel: true
    } }
  })
}

const status = '[data-testid="grok-media-eligibility-status"]'
const card = '[data-testid="grok-media-eligibility-card"]'

beforeEach(() => {
  vi.clearAllMocks()
  getMedia.mockReset().mockImplementation(async (id: number) => media(id))
  putMedia.mockReset().mockImplementation(async (id: number, mode: string) => media(id, mode, 'override_disabled'))
  update.mockReset().mockImplementation(async (id: number) => account(id))
})

describe('Grok media eligibility across an account switch during save', () => {
  it('does not send account 12 media change to account 13 or report success for 13', async () => {
    let resolveUpdate!: (value: Account) => void
    update.mockImplementationOnce(() => new Promise<Account>(resolve => { resolveUpdate = resolve }))

    const wrapper = mountModal(account(12))
    await flushPromises()
    await wrapper.get(`${card} input[value="disabled"]`).setValue(true)
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    expect(update).toHaveBeenCalledWith(12, expect.any(Object))

    await wrapper.setProps({ account: account(13) })
    await flushPromises()
    expect(wrapper.get(status).text()).toContain('billing_unobserved')

    resolveUpdate(account(12))
    await flushPromises()

    expect(putMedia).not.toHaveBeenCalledWith(13, expect.anything())
    expect(putMedia.mock.calls.every(([id]) => id !== 13)).toBe(true)
    expect(showSuccess).not.toHaveBeenCalled()
    expect(wrapper.emitted('updated')?.[0]?.[0]).toMatchObject({ id: 12 })
    expect(wrapper.find(`${card} [role="alert"]`).exists()).toBe(false)
    expect(wrapper.get(status).text()).not.toContain('override_disabled')
    expect(showWarning).toHaveBeenCalledTimes(1)
    expect(showWarning).toHaveBeenCalledWith('admin.accounts.grokMediaEligibility.partialSaveToast|{"name":"Fixture 12"}')
  })

  it('does not warn when no eligibility change was requested and the primary save races a switch', async () => {
    let resolveUpdate!: (value: Account) => void
    update.mockImplementationOnce(() => new Promise<Account>(resolve => { resolveUpdate = resolve }))

    const wrapper = mountModal(account(12))
    await flushPromises()
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    await wrapper.setProps({ account: account(13) })
    await flushPromises()
    resolveUpdate(account(12))
    await flushPromises()

    expect(putMedia).not.toHaveBeenCalled()
    expect(showWarning).not.toHaveBeenCalled()
    expect(wrapper.emitted('updated')?.[0]?.[0]).toMatchObject({ id: 12 })
  })

  it('does not warn after an eligibility PUT for the original account already succeeded before the switch', async () => {
    update.mockImplementationOnce(async () => account(12))
    const wrapper = mountModal(account(12))
    await flushPromises()
    await wrapper.get(`${card} input[value="disabled"]`).setValue(true)
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    expect(putMedia).toHaveBeenCalledWith(12, 'disabled')

    await wrapper.setProps({ account: account(13) })
    await flushPromises()

    expect(showWarning).not.toHaveBeenCalled()
    expect(wrapper.find(`${card} [role="alert"]`).exists()).toBe(false)
  })

  it('keeps the unconfirmed named warning when a dispatched PUT fails after the switch, without writing old state', async () => {
    let rejectPut!: (reason: Error) => void
    putMedia.mockImplementationOnce(() => new Promise((_, reject) => { rejectPut = reject }))

    const wrapper = mountModal(account(12))
    await flushPromises()
    await wrapper.get(`${card} input[value="disabled"]`).setValue(true)
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    expect(putMedia).toHaveBeenCalledWith(12, 'disabled')

    await wrapper.setProps({ account: account(13) })
    await flushPromises()
    const readsAfterSwitch = getMedia.mock.calls.length

    rejectPut(new Error('network down'))
    await flushPromises()

    expect(showWarning).toHaveBeenCalledTimes(1)
    expect(showWarning).toHaveBeenCalledWith('admin.accounts.grokMediaEligibility.partialSaveUnconfirmedToast|{"name":"Fixture 12"}')
    expect(showWarning).not.toHaveBeenCalledWith(expect.stringContaining('partialSaveToast|'))
    expect(putMedia.mock.calls.every(([id]) => id !== 13)).toBe(true)
    expect(getMedia.mock.calls.slice(readsAfterSwitch).every(([id]) => id !== 12)).toBe(true)
    expect(showSuccess).not.toHaveBeenCalled()
    expect(wrapper.emitted('updated')?.[0]?.[0]).toMatchObject({ id: 12 })
    expect(wrapper.find(`${card} [role="alert"]`).exists()).toBe(false)
  })
})

describe('Grok media partial toast locale parity', () => {
  const placeholders = (text: string) => [...text.matchAll(/\{(\w+)\}/g)].map(m => m[1]).sort()
  it.each(['partialSaveToast', 'partialSaveUnconfirmedToast'])('%s has matching {name} placeholders in EN and ZH', key => {
    const enText = (en as any).admin.accounts.grokMediaEligibility[key] as string
    const zhText = (zh as any).admin.accounts.grokMediaEligibility[key] as string
    expect(placeholders(enText)).toEqual(['name'])
    expect(placeholders(zhText)).toEqual(['name'])
  })
})
