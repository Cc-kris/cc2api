import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, reactive } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import type { Account, SimpleModeGroupReference } from '@/types'

const { authState, updateAccountMock } = vi.hoisted(() => ({
  authState: { isSimpleMode: false },
  updateAccountMock: vi.fn(),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => reactive(authState),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: updateAccountMock,
      checkMixedChannelRisk: vi.fn().mockResolvedValue({ has_risk: false }),
      fetchUpstreamModels: vi.fn().mockResolvedValue([]),
      listUpstreamMultiplierChanges: vi.fn().mockResolvedValue({ items: [], total: 0 }),
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({}),
    },
    tlsFingerprintProfiles: {
      list: vi.fn().mockResolvedValue([]),
    },
  },
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn(),
}))

import EditAccountModal from '../EditAccountModal.vue'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>',
})

const makeAccount = (): Account => ({
  id: 101,
  name: 'OpenAI Test',
  platform: 'openai',
  type: 'apikey',
  credentials: { api_key: 'sk-test-placeholder' },
  extra: {},
  proxy_id: null,
  concurrency: 5,
  priority: 1,
  rate_multiplier: 1,
  status: 'active',
  schedulable: true,
  overload_until: null,
  session_window_start: null,
  session_window_end: null,
  session_window_status: null,
  created_at: '2026-12-01T00:00:00Z',
  updated_at: '2026-12-01T00:00:00Z',
  group_ids: [1, 4],
  groups: [
    { id: 1, name: 'Active OpenAI', platform: 'openai', status: 'active' } as SimpleModeGroupReference & { status: string },
    { id: 4, name: 'Bound Inactive OpenAI', platform: 'openai', status: 'inactive' } as SimpleModeGroupReference & { status: string },
  ],
})

const candidateGroups = [
  { id: 1, name: 'Active OpenAI', platform: 'openai' as const, status: 'active' },
  { id: 2, name: 'Unbound Inactive OpenAI', platform: 'openai' as const, status: 'inactive' },
  { id: 3, name: 'Incompatible Anthropic', platform: 'anthropic' as const, status: 'active' },
]

function mountModal(simpleMode: boolean) {
  authState.isSimpleMode = simpleMode
  return mount(EditAccountModal, {
    props: {
      show: true,
      account: makeAccount(),
      proxies: [],
      groups: candidateGroups,
      groupsReady: true,
    },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false })],
      stubs: {
        BaseDialog: BaseDialogStub,
        Select: true,
        Icon: true,
        GroupBadge: { props: ['name'], template: '<span>{{ name }}</span>' },
        ModelWhitelistSelector: true,
        AccountQuotaInfo: true,
        AccountGroupsCell: true,
        TempUnschedulableEditor: true,
        UpstreamMultiplierHistory: true,
      },
    },
  })
}

describe('EditAccountModal inactive group governance (AC182)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    updateAccountMock.mockResolvedValue(makeAccount())
  })

  it.each([false, true])(
    'keeps bound inactive group visible for unbinding and hides unbound inactive / incompatible groups (simpleMode=%s)',
    async (simpleMode) => {
      const wrapper = mountModal(simpleMode)
      await flushPromises()

      expect(wrapper.find('input[type="checkbox"][value="1"]').exists()).toBe(true)
      expect(wrapper.find('input[type="checkbox"][value="4"]').exists()).toBe(true)
      expect(wrapper.text()).toContain('Bound Inactive OpenAI')
      expect(wrapper.find('[data-testid="group-inactive-badge"]').exists()).toBe(true)

      expect(wrapper.find('input[type="checkbox"][value="2"]').exists()).toBe(false)
      expect(wrapper.find('input[type="checkbox"][value="3"]').exists()).toBe(false)

      // Unbind the inactive group and save
      await wrapper.get('input[type="checkbox"][value="4"]').setValue(false)
      await wrapper.get('form#edit-account-form').trigger('submit')
      await flushPromises()

      expect(updateAccountMock).toHaveBeenCalledTimes(1)
      expect(updateAccountMock.mock.calls[0][1].group_ids).toEqual([1])
    },
  )
})
