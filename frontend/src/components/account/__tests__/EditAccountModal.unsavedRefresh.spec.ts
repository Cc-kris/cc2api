import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'

const { updateAccountMock, checkMixedChannelRiskMock, authIsSimpleMode } = vi.hoisted(() => ({
  updateAccountMock: vi.fn(),
  checkMixedChannelRiskMock: vi.fn(),
  authIsSimpleMode: { value: true }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn()
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    get isSimpleMode() {
      return authIsSimpleMode.value
    }
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: updateAccountMock,
      checkMixedChannelRisk: checkMixedChannelRiskMock,
      fetchUpstreamModels: vi.fn()
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({})
    },
    tlsFingerprintProfiles: {
      list: vi.fn().mockResolvedValue([])
    }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn()
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

import EditAccountModal from '../EditAccountModal.vue'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: {
    show: {
      type: Boolean,
      default: false
    }
  },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

function buildGrokOAuthAccount(extra: Record<string, unknown> = {}) {
  return {
    id: 5,
    name: 'Grok OAuth',
    notes: '',
    platform: 'grok',
    type: 'oauth',
    credentials: {
      expires_at: '2027-01-01T00:00:00Z',
      token_type: 'Bearer'
    },
    credentials_status: { has_access_token: true, has_refresh_token: true },
    extra,
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false,
    updated_at: '2026-11-19T12:00:00Z'
  } as any
}

function mountModal(account: any) {
  return mount(EditAccountModal, {
    props: {
      show: true,
      account,
      proxies: [],
      groups: []
    },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        Select: true,
        Icon: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true
      }
    }
  })
}

describe('EditAccountModal unsaved edits under background refresh', () => {
  beforeEach(() => {
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
  })

  const nameField = '[data-tour="edit-account-form-name"]'
  const notesField = 'textarea[placeholder="admin.accounts.notesPlaceholder"]'

  it('keeps edited text on refresh and saves against the latest account snapshot', async () => {
    const account = buildGrokOAuthAccount({ grok_billing_snapshot: { plan: 'SuperGrok', usage_percent: 20 } })
    const wrapper = mountModal(account)
    await wrapper.get<HTMLInputElement>(nameField).setValue('Unsaved draft name')
    await wrapper.get<HTMLTextAreaElement>(notesField).setValue('')
    const refreshed = {
      ...buildGrokOAuthAccount({ grok_billing_snapshot: { plan: 'SuperGrok', usage_percent: 55 } }),
      notes: 'New server note'
    }
    await wrapper.setProps({ account: refreshed })
    expect(wrapper.get<HTMLInputElement>(nameField).element.value).toBe('Unsaved draft name')
    expect(wrapper.get<HTMLTextAreaElement>(notesField).element.value).toBe('New server note')

    await wrapper.get<HTMLTextAreaElement>(notesField).setValue('')
    await wrapper.setProps({ account: { ...refreshed, updated_at: '2026-11-19T12:02:00Z' } })
    expect(wrapper.get<HTMLTextAreaElement>(notesField).element.value).toBe('')
    expect(updateAccountMock).not.toHaveBeenCalled()

    updateAccountMock.mockResolvedValue({ ...refreshed, name: 'Unsaved draft name', notes: '' })
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock).toHaveBeenCalledWith(refreshed.id, expect.objectContaining({
      name: 'Unsaved draft name',
      notes: '',
      extra: expect.objectContaining({ grok_billing_snapshot: { plan: 'SuperGrok', usage_percent: 55 } })
    }))
    wrapper.unmount()
  })

  it('discards old text drafts when switching accounts or reopening', async () => {
    const account = buildGrokOAuthAccount()
    const wrapper = mountModal(account)
    await wrapper.get<HTMLInputElement>(nameField).setValue('First draft')
    const other = { ...account, id: 6, name: 'Other account', notes: 'Other notes' }
    await wrapper.setProps({ account: other })
    expect(wrapper.get<HTMLInputElement>(nameField).element.value).toBe('Other account')
    await wrapper.get<HTMLTextAreaElement>(notesField).setValue('Second draft')
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    expect(wrapper.get<HTMLTextAreaElement>(notesField).element.value).toBe('Other notes')
    expect(updateAccountMock).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
