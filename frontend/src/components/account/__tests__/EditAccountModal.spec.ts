import { describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { mount, flushPromises } from '@vue/test-utils'

const { updateAccountMock, checkMixedChannelRiskMock, fetchUpstreamModelsMock, listUpstreamMultiplierChangesMock } = vi.hoisted(() => ({
  updateAccountMock: vi.fn(),
  checkMixedChannelRiskMock: vi.fn(),
  fetchUpstreamModelsMock: vi.fn(),
  listUpstreamMultiplierChangesMock: vi.fn()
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
    isSimpleMode: true
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: updateAccountMock,
      checkMixedChannelRisk: checkMixedChannelRiskMock,
      fetchUpstreamModels: fetchUpstreamModelsMock,
      listUpstreamMultiplierChanges: listUpstreamMultiplierChangesMock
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

const ModelWhitelistSelectorStub = defineComponent({
  name: 'ModelWhitelistSelector',
  props: {
    modelValue: {
      type: Array,
      default: () => []
    }
  },
  emits: ['update:modelValue'],
  template: `
    <div>
      <button
        type="button"
        data-testid="rewrite-to-snapshot"
        @click="$emit('update:modelValue', ['gpt-5.2-2025-12-11'])"
      >
        rewrite
      </button>
      <span data-testid="model-whitelist-value">
        {{ Array.isArray(modelValue) ? modelValue.join(',') : '' }}
      </span>
    </div>
  `
})

const SelectStub = defineComponent({
  name: 'SelectStub',
  props: {
    modelValue: {
      type: [String, Number, Boolean, null],
      default: ''
    },
    options: {
      type: Array,
      default: () => []
    }
  },
  emits: ['update:modelValue'],
  template: `
    <select
      v-bind="$attrs"
      :value="modelValue"
      @change="$emit('update:modelValue', $event.target.value)"
    >
      <option v-for="option in options" :key="option.value" :value="option.value">
        {{ option.label }}
      </option>
    </select>
  `
})

function buildAccount() {
  return {
    id: 1,
    name: 'OpenAI Key',
    notes: '',
    platform: 'openai',
    type: 'apikey',
    credentials: {
      api_key: 'sk-test',
      base_url: 'https://api.openai.com',
      model_mapping: {
        'gpt-5.2': 'gpt-5.2'
      }
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function buildVertexAccount() {
  return {
    id: 2,
    name: 'Vertex SA',
    notes: '',
    platform: 'gemini',
    type: 'service_account',
    credentials: {
      service_account_json: '{"type":"service_account","client_email":"sa@example.iam.gserviceaccount.com","private_key":"-----BEGIN PRIVATE KEY-----\\nMIIE\\n-----END PRIVATE KEY-----\\n"}',
      project_id: 'demo-project',
      client_email: 'sa@example.iam.gserviceaccount.com',
      location: 'us-central1',
      tier_id: 'vertex'
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function buildAntigravityAccount(projectId = 'configured-project') {
  return {
    id: 3,
    name: 'Antigravity OAuth',
    notes: '',
    platform: 'antigravity',
    type: 'oauth',
    credentials: {
      antigravity_project_id: projectId,
      project_id: 'synthetic-onboard-project',
      plan_type: 'pro',
      model_mapping: {
        'gemini-2.5-flash': 'gemini-2.5-flash'
      }
    },
    extra: {},
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    rate_multiplier: 1,
    status: 'active',
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false
  } as any
}

function mountModal(account = buildAccount()) {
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
        Icon: true,
        ProxySelector: true,
        GroupSelector: {
          name: 'GroupSelector',
          props: ['simpleMode', 'groups', 'modelValue'],
          emits: ['update:modelValue'],
          template: '<div data-testid="group-selector" />'
        },
        ModelWhitelistSelector: ModelWhitelistSelectorStub
      }
    }
  })
}

describe('EditAccountModal', () => {
  it('keeps an existing basic group and submits the selected group IDs in simple mode', async () => {
    const group = { id: 7, name: 'Existing group', platform: 'openai' }
    const account = { ...buildAccount(), groups: [group], group_ids: [7] }
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    const selector = wrapper.getComponent({ name: 'GroupSelector' })
    expect(selector.props('simpleMode')).toBe(true)
    expect(selector.props('groups')).toEqual([group])
    expect(selector.props('modelValue')).toEqual([7])
    selector.vm.$emit('update:modelValue', [])
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await flushPromises()
    expect(updateAccountMock).toHaveBeenLastCalledWith(1, expect.objectContaining({ group_ids: [] }))
  })

  it('does not overwrite an unconfigured upstream multiplier when unchanged', async () => {
    const account = buildAccount()
    account.upstream_cost_multiplier = null
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect((wrapper.get('[data-testid="upstream-cost-multiplier"]').element as HTMLInputElement).value).toBe('')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]).not.toHaveProperty('upstream_cost_multiplier')
    expect(updateAccountMock.mock.calls[0]?.[1]).not.toHaveProperty('upstream_cost_multiplier_change_reason')
  })

  it('requires a reason and submits decimal text when the upstream multiplier changes', async () => {
    const account = buildAccount()
    account.upstream_cost_multiplier = '1.0000'
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="upstream-cost-multiplier"]').setValue('1.2500')
    expect(wrapper.find('[data-testid="upstream-cost-multiplier-reason"]').exists()).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="upstream-cost-multiplier-reason"]').setValue('上游供应商价格调整')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]).toMatchObject({
      upstream_cost_multiplier: '1.2500',
      upstream_cost_multiplier_change_reason: '上游供应商价格调整'
    })
  })

  it('reopening the same account rehydrates the OpenAI whitelist from props', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('gpt-5.2')

    await wrapper.get('[data-testid="rewrite-to-snapshot"]').trigger('click')
    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('gpt-5.2-2025-12-11')

    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })

    expect(wrapper.get('[data-testid="model-whitelist-value"]').text()).toBe('gpt-5.2')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.model_mapping).toEqual({
      'gpt-5.2': 'gpt-5.2'
    })
  })

  it('submits OpenAI compact mode and compact-only model mapping', async () => {
    const account = buildAccount()
    account.extra = {
      openai_compact_mode: 'force_on'
    }
    account.credentials = {
      ...account.credentials,
      compact_model_mapping: {
        'gpt-5.4': 'gpt-5.4-openai-compact'
      }
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_compact_mode).toBe('force_on')
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.compact_model_mapping).toEqual({
      'gpt-5.4': 'gpt-5.4-openai-compact'
    })
  })

  it('submits the OpenAI structured output compatibility mode', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="openai-structured-output-mode-select"]').setValue('force_non_strict')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.structured_output_mode).toBe('force_non_strict')
  })

  it('disables text generation protocol when only embeddings requests are accepted', async () => {
    const account = buildAccount()
    account.credentials.openai_capabilities = ['embeddings']
    account.extra = {
      openai_responses_mode: 'force_responses',
      openai_responses_supported: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    const responsesModeSelect = wrapper.get<HTMLSelectElement>(
      '[data-testid="openai-responses-mode-select"]'
    )

    expect(responsesModeSelect.element.disabled).toBe(true)
    expect(wrapper.find('[data-testid="openai-responses-mode-not-applicable"]').exists()).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.openai_capabilities).toEqual([
      'embeddings'
    ])
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('openai_responses_mode')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_responses_supported).toBe(true)
  })

  it('labels the text endpoint capability from mode and probe result', async () => {
    const textCapabilityLabel = (wrapper: ReturnType<typeof mountModal>) => {
      const checkbox = wrapper.get('[data-testid="openai-endpoint-capability-chat_completions"]')
      return checkbox.element.closest('label')?.querySelector('span')?.textContent?.trim()
    }

    const mountWith = (extra: Record<string, unknown>) => {
      const account = buildAccount()
      account.extra = extra
      updateAccountMock.mockReset()
      checkMixedChannelRiskMock.mockReset()
      checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
      updateAccountMock.mockResolvedValue(account)
      return mountModal(account)
    }

    expect(
      textCapabilityLabel(
        mountWith({ openai_responses_mode: 'force_responses', openai_responses_supported: true })
      )
    ).toBe('admin.accounts.openai.capabilityResponses')
    expect(
      textCapabilityLabel(
        mountWith({ openai_responses_mode: 'force_chat_completions', openai_responses_supported: false })
      )
    ).toBe('admin.accounts.openai.capabilityChatCompletions')
    expect(
      textCapabilityLabel(mountWith({ openai_responses_supported: true }))
    ).toBe('admin.accounts.openai.capabilityResponsesAuto')
    expect(
      textCapabilityLabel(mountWith({ openai_responses_supported: false }))
    ).toBe('admin.accounts.openai.capabilityChatCompletionsAuto')
    expect(textCapabilityLabel(mountWith({}))).toBe('admin.accounts.openai.capabilityTextAuto')
  })

  it('submits Codex image tool force-inject mode as bridge override', async () => {
    const account = buildAccount()
    account.extra = {
      codex_image_generation_bridge: false,
      codex_image_generation_bridge_enabled: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageTool')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolDesc')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolEnabledDesc')

    await wrapper.get('button[data-testid="codex-image-tool-enabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_image_generation_bridge).toBe(true)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_bridge_enabled')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_explicit_tool_policy')
  })

  it('submits Codex image tool no-injection mode without strip policy', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('button[data-testid="codex-image-tool-disabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_image_generation_bridge).toBe(false)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_explicit_tool_policy')
  })

  it('submits Codex image tool block mode as strip policy and clears bridge override', async () => {
    const account = buildAccount()
    account.extra = {
      codex_image_generation_bridge: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolBlock')
    expect(wrapper.text()).toContain('admin.accounts.openai.codexImageToolBlockDesc')

    await wrapper.get('button[data-testid="codex-image-tool-block"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_image_generation_explicit_tool_policy).toBe('strip')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_bridge')
  })

  it('loads strip policy as block mode and clears both keys when reset to inherit', async () => {
    const account = buildAccount()
    account.extra = {
      codex_image_generation_explicit_tool_policy: 'strip'
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('button[data-testid="codex-image-tool-inherit"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_explicit_tool_policy')
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_bridge')
  })

  it('loads legacy bridge_enabled key as force-inject and clears it on save', async () => {
    const account = buildAccount()
    account.extra = {
      codex_image_generation_bridge_enabled: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    const enabledButton = wrapper.get('button[data-testid="codex-image-tool-enabled"]')
    expect(enabledButton.classes().join(' ')).toContain('emerald')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.codex_image_generation_bridge).toBe(true)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('codex_image_generation_bridge_enabled')
  })
  it('removes upstream prepaid and deprecated upstream warning fields when saving', async () => {
    const account = buildAccount()
    account.credentials = {
      ...account.credentials,
      pool_mode: false
    }
    account.extra = {
      ...(account.extra || {}),
      upstream_prepaid_amount: 120,
      upstream_warning_amount: 10,
      upstream_notify_enabled: true
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="pool-mode-toggle"]').trigger('click')
    expect(wrapper.find('[data-testid="upstream-prepaid-amount"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="upstream-warning-amount"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="upstream-notify-enabled"]').exists()).toBe(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.credentials?.pool_mode).toBe(true)
    expect(payload?.extra).not.toHaveProperty('upstream_prepaid_amount')
    expect(payload?.extra).not.toHaveProperty('upstream_warning_amount')
    expect(payload?.extra).not.toHaveProperty('upstream_notify_enabled')
  })

  it('fetches upstream models and saves identity model mappings', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    fetchUpstreamModelsMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    fetchUpstreamModelsMock.mockResolvedValue([
      { id: 'z-model', type: 'model', display_name: 'z-model', created_at: '' },
      { id: 'a-model', type: 'model', display_name: 'a-model', created_at: '' },
      { id: 'z-model', type: 'model', display_name: 'z-model', created_at: '' }
    ])

    const wrapper = mountModal(account)

    await wrapper.findAll('button').find((button) => button.text().includes('admin.accounts.modelMapping'))!.trigger('click')
    const fetchButton = wrapper.findAll('button').find((button) => button.text().includes('admin.accounts.fetchUpstreamModels'))
    expect(fetchButton).toBeTruthy()
    await fetchButton!.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(fetchUpstreamModelsMock).toHaveBeenCalledWith(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.model_mapping).toEqual({
      'z-model': 'z-model',
      'a-model': 'a-model'
    })
  })


  it('fetches upstream models and saves mappings for Anthropic setup token accounts', async () => {
    const account = buildAccount()
    account.id = 2
    account.name = 'Anthropic Setup Token'
    account.platform = 'anthropic'
    account.type = 'setup-token'
    account.credentials = {
      access_token: 'claude-token',
      model_mapping: {
        'claude-old': 'claude-new'
      }
    }
    account.extra = {}
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    fetchUpstreamModelsMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    fetchUpstreamModelsMock.mockResolvedValue([
      { id: 'claude-opus-4-1', type: 'model', display_name: 'claude-opus-4-1', created_at: '' },
      { id: 'claude-sonnet-4-5', type: 'model', display_name: 'claude-sonnet-4-5', created_at: '' }
    ])

    const wrapper = mountModal(account)

    await wrapper.findAll('button').find((button) => button.text().includes('admin.accounts.modelMapping'))!.trigger('click')
    const fetchButton = wrapper.findAll('button').find((button) => button.text().includes('admin.accounts.fetchUpstreamModels'))
    expect(fetchButton).toBeTruthy()
    await fetchButton!.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(fetchUpstreamModelsMock).toHaveBeenCalledWith(2)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.model_mapping).toEqual({
      'claude-opus-4-1': 'claude-opus-4-1',
      'claude-sonnet-4-5': 'claude-sonnet-4-5'
    })
  })

  it('does not fetch upstream models when OpenAI passthrough is enabled', async () => {
    const account = buildAccount()
    account.extra = { openai_passthrough: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    fetchUpstreamModelsMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    const text = wrapper.text()
    expect(text).toContain('admin.accounts.openai.modelRestrictionDisabledByPassthrough')
    expect(text).not.toContain('admin.accounts.fetchUpstreamModels')
    expect(fetchUpstreamModelsMock).not.toHaveBeenCalled()
  })

  it('persists and reloads model scope while legacy rules default to account', async () => {
    const account = buildAccount()
    account.credentials.temp_unschedulable_enabled = true
    account.credentials.temp_unschedulable_rules = [{ error_code: 503, keywords: ['busy'], duration_minutes: 5 }]
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    const scope = '[aria-label="admin.accounts.tempUnschedulable.scope"]'
    expect((wrapper.get(scope).element as HTMLSelectElement).value).toBe('account')
    await wrapper.get(scope).setValue('model')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    const credentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(credentials.temp_unschedulable_rules[0].scope).toBe('model')
    await wrapper.setProps({ account: { ...account, credentials }, show: false })
    await wrapper.setProps({ show: true })
    expect((wrapper.get(scope).element as HTMLSelectElement).value).toBe('model')
  })

  it('validates, normalizes, saves and reloads pool status codes', async () => {
    const account = buildAccount()
    account.credentials.pool_mode = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    const selector = 'input[placeholder="400, 401, 403, 429, 502, 503, 504, 529"]'
    await wrapper.get(selector).setValue('429.5, 700')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).not.toHaveBeenCalled()
    expect(wrapper.get(selector).attributes('aria-invalid')).toBe('true')
    await wrapper.get(selector).setValue('529, 429, 429, 502')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    const credentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(credentials.pool_mode_retry_status_codes).toEqual([429, 502, 529])
    expect(credentials.pool_mode_retry_count).toBe(2)
    await wrapper.setProps({ account: { ...account, credentials }, show: false })
    await wrapper.setProps({ show: true })
    expect((wrapper.get(selector).element as HTMLInputElement).value).toBe('429, 502, 529')
    // Explicit [] must survive edit/reload; blank remains the default policy.
    await wrapper.get(selector).setValue('[]')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    const emptyCredentials = updateAccountMock.mock.calls[1]?.[1]?.credentials
    expect(emptyCredentials.pool_mode_retry_status_codes).toEqual([])
    await wrapper.setProps({ account: { ...account, credentials: emptyCredentials }, show: false })
    await wrapper.setProps({ show: true })
    expect((wrapper.get(selector).element as HTMLInputElement).value).toBe('[]')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[2]?.[1]?.credentials.pool_mode_retry_status_codes).toEqual([])
    await wrapper.get(selector).setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock.mock.calls[3]?.[1]?.credentials).not.toHaveProperty('pool_mode_retry_status_codes')
  })
})

// V03-R11：账号 extra.upstream_request_id_header（上游请求 ID 头）
describe('EditAccountModal upstream request id header', () => {
  const prepare = (extra: Record<string, unknown> = {}) => {
    const account = buildAccount()
    account.extra = extra
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)
    return { account, wrapper: mountModal(account) }
  }

  it('loads the configured header and saves the trimmed value into extra', async () => {
    const { wrapper } = prepare({ upstream_request_id_header: 'request-id', base_rpm: 5 })
    const input = wrapper.get('[data-testid="upstream-request-id-header"]')
    expect((input.element as HTMLInputElement).value).toBe('request-id')

    await input.setValue('  X-Oneapi-Request-Id  ')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const extra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(extra.upstream_request_id_header).toBe('X-Oneapi-Request-Id')
  })

  it('clearing the field removes the key so the backend default x-request-id applies', async () => {
    const { wrapper } = prepare({ upstream_request_id_header: 'request-id' })
    await wrapper.get('[data-testid="upstream-request-id-header"]').setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('upstream_request_id_header')
  })

  it('blocks submit for a 65-character or newline header name (AC32)', async () => {
    for (const bad of ['x'.repeat(65), 'X Request Id']) {
      const { wrapper } = prepare()
      await wrapper.get('[data-testid="upstream-request-id-header"]').setValue(bad)
      expect(wrapper.find('[data-testid="upstream-request-id-header-error"]').exists()).toBe(true)
      await wrapper.get('form#edit-account-form').trigger('submit.prevent')
      expect(updateAccountMock).not.toHaveBeenCalled()
    }
  })

  it.each([
    { name: 'an unchanged fallback', entered: 'configured-project', expected: 'configured-project' },
    { name: 'a trimmed replacement', entered: '  updated-project  ', expected: 'updated-project' },
    { name: 'a cleared fallback', entered: '', expected: undefined }
  ])('submits $name without touching other Antigravity credentials', async ({ entered, expected }) => {
    const account = buildAntigravityAccount()
    // Edit receives the redacted admin DTO, not a refresh or access token.
    const originalCredentials = structuredClone(account.credentials)
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const input = wrapper.get<HTMLInputElement>('[data-testid="antigravity-project-id-input"]')
    expect(input.element.value).toBe('configured-project')
    if (entered !== input.element.value) await input.setValue(entered)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const { antigravity_project_id: _originalFallback, ...preserved } = originalCredentials
    const credentials = updateAccountMock.mock.calls[0][1].credentials
    expect(credentials).toEqual(expected === undefined ? preserved : {
      ...preserved, antigravity_project_id: expected
    })
    expect(credentials).not.toHaveProperty('refresh_token')
    expect(credentials).not.toHaveProperty('access_token')
    expect(account.credentials).toEqual(originalCredentials)
    wrapper.unmount()
  })

  it('writes images_url_to_b64_json into extra when toggled on', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-images-url-to-b64-json-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')
    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.images_url_to_b64_json).toBe(true)
  })

  it('writes restricted openai_image_size_tiers into extra when tiers are deselected', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await flushPromises()
    await wrapper.get('[data-testid="openai-image-size-tier-1K"]').setValue(false)
    await wrapper.get('[data-testid="openai-image-size-tier-2K"]').setValue(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.openai_image_size_tiers).toEqual(['4K'])
  })

  it('removes openai_image_size_tiers from extra when every tier is allowed', async () => {
    const account = buildAccount()
    account.extra = { openai_image_size_tiers: ['4K'] }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await flushPromises()
    await wrapper.get('[data-testid="openai-image-size-tier-1K"]').setValue(true)
    await wrapper.get('[data-testid="openai-image-size-tier-2K"]').setValue(true)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('openai_image_size_tiers')
  })

  it('shows quota limit card for Vertex SA account and keeps quota limits on save', async () => {
    const account = buildVertexAccount()
    account.extra = { quota_limit: 200, quota_daily_limit: 20, quota_used: 35.5 }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect(wrapper.findComponent({ name: 'QuotaLimitCard' }).exists()).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const extra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(extra?.quota_limit).toBe(200)
    expect(extra?.quota_daily_limit).toBe(20)
    expect(extra?.quota_weekly_limit).toBeUndefined()
  })

  it('keeps the redacted Vertex API key when saving without entering a new one', async () => {
    const account = buildVertexAccount()
    account.credentials = {
      auth_mode: 'apikey',
      project_id: 'demo-project',
      location: 'us-central1',
      tier_id: 'vertex'
    }
    account.credentials_status = { has_api_key: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    expect(wrapper.find('[data-testid="edit-vertex-api-key-input"]').exists()).toBe(true)
    await wrapper.get('[data-testid="edit-vertex-api-key-project-id-input"]').setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const credentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(credentials).toMatchObject({ auth_mode: 'apikey', location: 'us-central1', tier_id: 'vertex' })
    expect(credentials).not.toHaveProperty('api_key')
    expect(credentials).not.toHaveProperty('project_id')
  })

  it('submits a rotated Vertex API key', async () => {
    const account = buildVertexAccount()
    account.credentials = { auth_mode: 'apikey', location: 'global', tier_id: 'vertex' }
    account.credentials_status = { has_api_key: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="edit-vertex-api-key-input"]').setValue(' rotated-key ')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.api_key).toBe('rotated-key')
  })

  it('blocks Vertex API key save when no key exists and none is entered', async () => {
    const account = buildVertexAccount()
    account.credentials = { auth_mode: 'apikey', location: 'global', tier_id: 'vertex' }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).not.toHaveBeenCalled()
  })

  it('removes images_url_to_b64_json from extra when toggled off', async () => {
    const account = buildAccount()
    account.extra = { images_url_to_b64_json: true }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="openai-images-url-to-b64-json-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')
    await toggle.trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).toBeDefined()
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra).not.toHaveProperty('images_url_to_b64_json')
  })

  it('loads and saves Gemini custom upstream explicit cache settings', async () => {
    const account = {
      ...buildAccount(),
      platform: 'gemini',
      type: 'apikey',
      credentials: {
        base_url: 'https://relay.example.com',
        explicit_cache_upstream: true,
        explicit_cache_upstream_max_ttl_seconds: 1800
      },
      credentials_status: { has_api_key: true }
    } as any
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const toggle = wrapper.get('[data-testid="edit-gemini-explicit-cache-upstream-toggle"]')
    const ttlInput = wrapper.get('[data-testid="edit-gemini-explicit-cache-max-ttl-input"]')
    expect((toggle.element as HTMLInputElement).checked).toBe(true)
    expect((ttlInput.element as HTMLInputElement).value).toBe('1800')

    await ttlInput.setValue('3600')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials).toMatchObject({
      explicit_cache_upstream: true,
      explicit_cache_upstream_max_ttl_seconds: 3600
    })

    // Blank TTL clears the cap while keeping the toggle enabled.
    await ttlInput.setValue('')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).toHaveBeenCalledTimes(2)
    expect(updateAccountMock.mock.calls[1]?.[1]?.credentials?.explicit_cache_upstream).toBe(true)
    expect(updateAccountMock.mock.calls[1]?.[1]?.credentials).not.toHaveProperty(
      'explicit_cache_upstream_max_ttl_seconds'
    )
  })

  it('hides Gemini explicit cache upstream toggle for official AI Studio base URL', async () => {
    const account = {
      ...buildAccount(),
      platform: 'gemini',
      type: 'apikey',
      credentials: { base_url: 'https://generativelanguage.googleapis.com' },
      credentials_status: { has_api_key: true }
    } as any
    const wrapper = mountModal(account)
    expect(wrapper.find('[data-testid="edit-gemini-explicit-cache-section"]').exists()).toBe(false)
  })

  it('preserves anomalous historical TTL with warning and blocks save until corrected', async () => {
    const account = {
      ...buildAccount(),
      platform: 'gemini',
      type: 'apikey',
      credentials: {
        base_url: 'https://relay.example.com',
        explicit_cache_upstream: true,
        explicit_cache_upstream_max_ttl_seconds: '9223372037'
      },
      credentials_status: { has_api_key: true }
    } as any
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    const ttlInput = wrapper.get('[data-testid="edit-gemini-explicit-cache-max-ttl-input"]')
    expect((ttlInput.element as HTMLInputElement).value).toBe('9223372037')
    expect(wrapper.find('[data-testid="edit-gemini-explicit-cache-max-ttl-warning"]').exists()).toBe(true)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).not.toHaveBeenCalled()
  })

  it('hydrates and submits independent OpenAI 5h/7d auto-pause thresholds and removes legacy limits', async () => {
    const account = buildAccount()
    account.extra = {
      auto_pause_5h_threshold: 0.925,
      auto_pause_7d_threshold: 0.85,
      auto_pause_5h_limit: 100,
      auto_pause_7d_limit: 200
    }
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    const input5h = wrapper.get<HTMLInputElement>('[data-testid="auto-pause-5h-threshold"]')
    const input7d = wrapper.get<HTMLInputElement>('[data-testid="auto-pause-7d-threshold"]')
    expect(input5h.element.value).toBe('92.5')
    expect(input7d.element.value).toBe('85')

    await input5h.setValue('')
    await input7d.setValue('96')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const extra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(extra?.auto_pause_5h_threshold).toBeUndefined()
    expect(extra?.auto_pause_7d_threshold).toBe(0.96)
    expect(extra?.auto_pause_5h_limit).toBeUndefined()
    expect(extra?.auto_pause_7d_limit).toBeUndefined()
  })

  it('submits OpenAI quota auto-pause disable flags independently per window', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="auto-pause-5h-disabled"]').trigger('click')
    expect(wrapper.get<HTMLInputElement>('[data-testid="auto-pause-5h-threshold"]').element.disabled).toBe(true)
    expect(wrapper.get<HTMLInputElement>('[data-testid="auto-pause-7d-threshold"]').element.disabled).toBe(false)
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.auto_pause_5h_disabled).toBe(true)
    expect(updateAccountMock.mock.calls[0]?.[1]?.extra?.auto_pause_7d_disabled).toBeUndefined()
  })

  it('blocks submit when OpenAI auto-pause threshold is out of range', async () => {
    const account = buildAccount()
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="auto-pause-5h-threshold"]').setValue('101')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    expect(updateAccountMock).not.toHaveBeenCalled()
  })

  it('R47-01: persists all four auto-pause fields and deletes legacy limits for OpenAI setup-token accounts', async () => {
    const account = {
      ...buildAccount(),
      platform: 'openai',
      type: 'setup-token',
      extra: {
        existing_key: 'keep-me',
        auto_pause_5h_limit: 50,
        auto_pause_7d_limit: 100
      }
    } as any
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)
    await wrapper.get('[data-testid="auto-pause-5h-threshold"]').setValue('56.7')
    await wrapper.get('[data-testid="auto-pause-7d-threshold"]').setValue('81.4')
    await wrapper.get('[data-testid="auto-pause-5h-disabled"]').trigger('click')
    await wrapper.get('[data-testid="auto-pause-7d-disabled"]').trigger('click')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const extra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(extra).toMatchObject({
      existing_key: 'keep-me',
      auto_pause_5h_threshold: 0.567,
      auto_pause_7d_threshold: 0.814,
      auto_pause_5h_disabled: true,
      auto_pause_7d_disabled: true
    })
    expect(extra).not.toHaveProperty('auto_pause_5h_limit')
    expect(extra).not.toHaveProperty('auto_pause_7d_limit')
  })

  it('R47-02: preserves untouched high-precision and legacy-typed auto-pause extra values when only editing notes', async () => {
    const firstAccount = {
      ...buildAccount(),
      extra: {
        auto_pause_5h_threshold: 0.9234,
        auto_pause_7d_threshold: 0.0004,
        auto_pause_5h_disabled: 1,
        auto_pause_7d_disabled: 'true'
      }
    } as any
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
    updateAccountMock.mockResolvedValue(firstAccount)

    const wrapper = mountModal(firstAccount)
    expect(wrapper.get<HTMLInputElement>('[data-testid="auto-pause-5h-threshold"]').element.value).toBe('92.3')
    expect(wrapper.get<HTMLInputElement>('[data-testid="auto-pause-7d-threshold"]').element.value).toBe('0')
    expect(wrapper.get<HTMLInputElement>('[data-testid="auto-pause-5h-threshold"]').element.disabled).toBe(true)
    expect(wrapper.get<HTMLInputElement>('[data-testid="auto-pause-7d-threshold"]').element.disabled).toBe(true)

    await wrapper.find('textarea').setValue('only notes updated')
    await wrapper.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const firstExtra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(firstExtra?.auto_pause_5h_threshold).toBe(0.9234)
    expect(firstExtra?.auto_pause_7d_threshold).toBe(0.0004)
    expect(firstExtra?.auto_pause_5h_disabled).toBe(1)
    expect(firstExtra?.auto_pause_7d_disabled).toBe('true')
    wrapper.unmount()

    const stringAccount = {
      ...buildAccount(),
      extra: {
        auto_pause_5h_threshold: '0.85',
        auto_pause_7d_threshold: 0.9234
      }
    } as any
    updateAccountMock.mockReset()
    updateAccountMock.mockResolvedValue(stringAccount)

    const wrapper2 = mountModal(stringAccount)
    expect(wrapper2.get<HTMLInputElement>('[data-testid="auto-pause-5h-threshold"]').element.value).toBe('85')
    await wrapper2.find('textarea').setValue('notes again')
    await wrapper2.get('form#edit-account-form').trigger('submit.prevent')

    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    const secondExtra = updateAccountMock.mock.calls[0]?.[1]?.extra
    expect(secondExtra?.auto_pause_5h_threshold).toBe('0.85')
    expect(secondExtra?.auto_pause_7d_threshold).toBe(0.9234)
    wrapper2.unmount()
  })
})
