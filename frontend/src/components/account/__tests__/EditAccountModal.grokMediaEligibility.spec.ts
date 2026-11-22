import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'

const { update, getMedia, putMedia, showSuccess } = vi.hoisted(() => ({
  update: vi.fn(), getMedia: vi.fn(), putMedia: vi.fn(), showSuccess: vi.fn()
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess, showInfo: vi.fn() })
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
  ...await importOriginal<typeof import('vue-i18n')>(), useI18n: () => ({ t: (key: string) => key })
}))

import EditAccountModal from '../EditAccountModal.vue'

const account = (id: number, type: Account['type'] = 'oauth'): Account => ({
  id, platform: 'grok', type, name: 'Fixture', status: 'active', notes: '',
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
  update.mockImplementation(async (id: number) => account(id))
  putMedia.mockImplementation(async (id: number, mode: string) => media(id, mode, 'override_enabled'))
})

describe('Grok media eligibility editor', () => {
  it('offers explicit modes only for OAuth and waits for form submission', async () => {
    const wrapper = mountModal()
    await flushPromises()
    expect(wrapper.get(status).text()).toContain('billing_unobserved')
    await wrapper.get(`${card} input[value="enabled"]`).setValue(true)
    expect(wrapper.get(card).text()).toContain('forceEnableWarning')
    expect(putMedia).not.toHaveBeenCalled()
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    expect(putMedia).toHaveBeenCalledWith(12, 'enabled')
    expect(wrapper.emitted('updated')?.[0]?.[0]).toMatchObject({ extra: { grok_media_eligible: true } })
    expect(mountModal(account(13, 'apikey')).find(card).exists()).toBe(false)
  })

  it('rereads and reports partial save without announcing success', async () => {
    putMedia.mockRejectedValueOnce(new Error('not confirmed'))
    const wrapper = mountModal()
    await flushPromises()
    await wrapper.get(`${card} input[value="disabled"]`).setValue(true)
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    expect(getMedia.mock.calls).toEqual([[12], [12]])
    expect(wrapper.get(`${card} [role="alert"]`).text()).toContain('partialSave')
    expect(wrapper.emitted('updated')).toHaveLength(1)
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(showSuccess).not.toHaveBeenCalled()
  })

  it('does not paint a response from the previously open account', async () => {
    let resolvePrevious!: (state: ReturnType<typeof media>) => void
    getMedia.mockImplementationOnce(() => new Promise(resolve => { resolvePrevious = resolve }))
    getMedia.mockResolvedValueOnce(media(13, 'disabled', 'override_disabled'))
    const wrapper = mountModal()
    await wrapper.setProps({ account: account(13) })
    await flushPromises()
    resolvePrevious(media(12, 'enabled', 'override_enabled'))
    await flushPromises()
    expect(wrapper.get(status).text()).toContain('override_disabled')
    expect(wrapper.get(status).text()).not.toContain('override_enabled')
  })
})
