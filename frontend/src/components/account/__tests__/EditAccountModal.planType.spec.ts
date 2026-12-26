import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'

const { updateAccountMock } = vi.hoisted(() => ({
  updateAccountMock: vi.fn()
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
    showWarning: vi.fn()
  })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    isSimpleMode: true
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: updateAccountMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      fetchUpstreamModels: vi.fn().mockResolvedValue([]),
      listUpstreamMultiplierChanges: vi.fn().mockResolvedValue({ items: [] }),
      getTeamWorkspaceBlockStatus: vi.fn().mockResolvedValue({ blocked: false })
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
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const SelectStub = defineComponent({
  name: 'SelectStub',
  props: {
    modelValue: { type: [String, Number, Boolean, null], default: '' },
    options: { type: Array, default: () => [] }
  },
  emits: ['update:modelValue'],
  template: `
    <select
      v-bind="$attrs"
      :value="modelValue"
      @change="$emit('update:modelValue', $event.target.value)"
    >
      <option v-for="option in options" :key="String(option.value)" :value="option.value">
        {{ option.label }}
      </option>
    </select>
  `
})

function buildAccount(overrides: Partial<Account> = {}): Account {
  return {
    id: 11,
    name: 'OpenAI Account',
    platform: 'openai',
    type: 'oauth',
    credentials: { plan_type: 'plus' },
    extra: {},
    proxy_id: null,
    concurrency: 3,
    priority: 1,
    status: 'active',
    error_message: null,
    last_used_at: null,
    expires_at: null,
    auto_pause_on_expired: false,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides
  } as Account
}

function mountModal(account: Account) {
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
        Select: SelectStub,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        GrokModelDiagnosticsPanel: true,
        GrokModelRestrictionEditor: true,
        GrokBaseUrlPresets: true,
        QuotaLimitCard: true,
        HeaderOverrideEditor: true,
        AccountUpstreamMultiplierHistory: true,
        ProxyAdBanner: true,
        ConfirmDialog: true,
        Icon: true
      }
    }
  })
}

describe('EditAccountModal OpenAI plan_type override (V09-AC128)', () => {
  beforeEach(() => {
    updateAccountMock.mockReset()
    updateAccountMock.mockResolvedValue({ id: 11, status: 'active' })
  })

  it('shows plan_type override for OpenAI user OAuth and saves override to extra.plan_type without pinning credentials.plan_type', async () => {
    const wrapper = mountModal(buildAccount({ credentials: { plan_type: 'plus' }, extra: {} }))
    try {
      await flushPromises()
      const select = wrapper.get('[data-testid="openai-plan-type-select"]')
      expect((select.element as HTMLSelectElement).value).toBe('')

      await select.setValue('team')
      await wrapper.find('form').trigger('submit')
      await flushPromises()

      expect(updateAccountMock).toHaveBeenCalledTimes(1)
      const [, payload] = updateAccountMock.mock.calls[0]
      expect(payload.extra.plan_type).toBe('team')
    } finally {
      wrapper.unmount()
    }
  })

  it('loads existing extra.plan_type override and clears it when set to auto', async () => {
    const wrapper = mountModal(buildAccount({ extra: { plan_type: 'pro', base_rpm: 12 } }))
    try {
      await flushPromises()
      const select = wrapper.get('[data-testid="openai-plan-type-select"]')
      expect((select.element as HTMLSelectElement).value).toBe('pro')

      await select.setValue('')
      await wrapper.find('form').trigger('submit')
      await flushPromises()

      expect(updateAccountMock).toHaveBeenCalledTimes(1)
      const [, payload] = updateAccountMock.mock.calls[0]
      expect(payload.extra).not.toHaveProperty('plan_type')
      expect(payload.extra.base_rpm).toBe(12)
    } finally {
      wrapper.unmount()
    }
  })

  it.each([
    ['OpenAI API Key', { platform: 'openai', type: 'apikey', credentials: { base_url: 'https://api.openai.com' }, credentials_status: { has_api_key: true }, extra: { plan_type: 'pro', custom_key: 'keep' } }],
    ['OpenAI PAT', { platform: 'openai', type: 'oauth', credentials: { auth_mode: 'personalAccessToken' }, extra: { plan_type: 'pro', custom_key: 'keep' } }],
    ['OpenAI legacy PAT', { platform: 'openai', type: 'oauth', credentials: { openai_auth_mode: 'personal_access_token' }, extra: { plan_type: 'pro', custom_key: 'keep' } }],
    ['OpenAI Agent Identity', { platform: 'openai', type: 'oauth', credentials: { auth_mode: 'agentIdentity' }, extra: { plan_type: 'pro', custom_key: 'keep' } }],
    ['Anthropic OAuth', { platform: 'anthropic', type: 'oauth', credentials: {}, extra: { plan_type: 'pro', custom_key: 'keep', base_rpm: 5 } }],
    ['Anthropic setup-token', { platform: 'anthropic', type: 'setup-token', credentials: {}, extra: { plan_type: 'pro', custom_key: 'keep' } }],
    ['Anthropic API Key', { platform: 'anthropic', type: 'apikey', credentials: { base_url: 'https://api.anthropic.com' }, credentials_status: { has_api_key: true }, extra: { plan_type: 'pro', custom_key: 'keep' } }],
    ['Antigravity OAuth', { platform: 'antigravity', type: 'oauth', credentials: {}, extra: { plan_type: 'pro', custom_key: 'keep' } }],
    ['Grok OAuth', { platform: 'grok', type: 'oauth', credentials: {}, extra: { plan_type: 'pro', custom_key: 'keep' } }]
  ] as const)('hides plan_type override and strips legacy extra.plan_type while preserving other keys for %s', async (_label, overrides) => {
    const wrapper = mountModal(buildAccount(overrides as Partial<Account>))
    try {
      await flushPromises()
      expect(wrapper.find('[data-testid="openai-plan-type-section"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="openai-plan-type-select"]').exists()).toBe(false)

      await wrapper.find('form').trigger('submit')
      await flushPromises()

      expect(updateAccountMock).toHaveBeenCalledTimes(1)
      const [, payload] = updateAccountMock.mock.calls[0]
      expect(payload.extra).not.toHaveProperty('plan_type')
      expect(payload.extra.custom_key).toBe('keep')
    } finally {
      wrapper.unmount()
    }
  })
})
