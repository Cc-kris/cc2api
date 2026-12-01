import { beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount } from '@vue/test-utils'

const fetchUpstreamModels = vi.hoisted(() => vi.fn())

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
      fetchUpstreamModels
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

function buildGrokOAuthAccount(
  credentials: Record<string, unknown> = {},
  extra: Record<string, unknown> = {}
) {
  return {
    id: 5,
    name: 'Grok OAuth',
    notes: '',
    platform: 'grok',
    type: 'oauth',
    credentials: {
      expires_at: '2027-01-01T00:00:00Z',
      token_type: 'Bearer',
      ...credentials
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
    auto_pause_on_expired: false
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

describe('EditAccountModal Grok upstream config', () => {
  beforeEach(() => {
    authIsSimpleMode.value = true
    updateAccountMock.mockReset()
    checkMixedChannelRiskMock.mockReset()
    fetchUpstreamModels.mockReset()
    checkMixedChannelRiskMock.mockResolvedValue({ has_risk: false })
  })

  it('keeps mapping and whitelist drafts mounted across mode switches and same-account refreshes', async () => {
    const account = { ...buildGrokOAuthAccount({ model_mapping: { Alias: 'saved-target' } }), updated_at: '2026-11-19T12:00:00Z' }
    const wrapper = mountModal(account)
    const row = () => wrapper.get('[data-testid=grok-mapping-row]')
    const target = () => row().findAll<HTMLInputElement>('input')[1]
    const originalId = target().attributes('id')
    const selector = wrapper.get('model-whitelist-selector-stub').element
    await target().setValue('draft-target')
    await wrapper.get('[data-testid=grok-mode-whitelist]').trigger('click')
    expect(wrapper.get('[data-testid=grok-mode-whitelist]').attributes('aria-pressed')).toBe('true')
    expect(wrapper.get('model-whitelist-selector-stub').element).toBe(selector)
    await wrapper.setProps({ account: { ...account, updated_at: '2026-11-19T12:01:00Z' } })
    await wrapper.get('[data-testid=grok-mode-mapping]').trigger('click')
    expect(target().element.value).toBe('draft-target')
    expect(target().attributes('id')).toBe(originalId)
    await wrapper.setProps({ account: { ...account, id: 6, credentials: { model_mapping: { Other: 'other-target' } } } })
    expect(target().element.value).toBe('other-target')
    wrapper.unmount()
  })

  it('drops stale import replies and adds only new model IDs to the current draft', async () => {
    const account = { ...buildGrokOAuthAccount({ model_mapping: { Alias: 'saved-target' } }), updated_at: '2026-11-19T12:00:00Z' }
    let finishOld!: (value: Array<{ id: string }>) => void
    let finishNew!: (value: Array<{ id: string }>) => void
    fetchUpstreamModels.mockReturnValueOnce(new Promise(resolve => { finishOld = resolve }))
      .mockReturnValueOnce(new Promise(resolve => { finishNew = resolve }))
    const wrapper = mountModal(account)
    const importButton = wrapper.get('[data-testid=grok-add-upstream-mappings]')
    await importButton.trigger('click')
    await importButton.trigger('click')
    expect(fetchUpstreamModels).toHaveBeenCalledTimes(1)
    await wrapper.setProps({ account: { ...account, updated_at: '2026-11-19T12:01:00Z' } })
    await importButton.trigger('click')
    expect(fetchUpstreamModels).toHaveBeenCalledTimes(2)
    const target = wrapper.get('[data-testid=grok-mapping-row]').findAll<HTMLInputElement>('input')[1]
    await target.setValue('new-draft-target')
    finishOld([{ id: 'stale-model' }])
    await flushPromises()
    expect(importButton.attributes('aria-disabled')).toBe('true')
    finishNew([{ id: 'Alias' }, { id: 'new-model' }, { id: 'new-model' }])
    await flushPromises()
    expect(wrapper.findAll<HTMLInputElement>('[data-testid=grok-mapping-row] input').map(input => input.element.value))
      .toEqual(['Alias', 'new-draft-target', 'new-model', 'new-model'])
    expect(importButton.attributes('aria-disabled')).toBe('false')
    wrapper.unmount()
  })

  it('uses unique stable field names for duplicate draft rows and restores focus after deletion', async () => {
    const wrapper = mountModal(buildGrokOAuthAccount({ model_mapping: { Alias: 'saved-target' } }))
    document.body.append(wrapper.element)
    const add = wrapper.get('[data-testid=grok-add-mapping]')
    await add.trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(wrapper.findAll('[data-testid=grok-mapping-row] input')[2].element)
    await add.trigger('click')
    await flushPromises()
    const fields = wrapper.findAll('[data-testid=grok-mapping-row] input')
    expect(new Set(fields.map(field => field.attributes('id'))).size).toBe(6)
    expect(document.activeElement).toBe(fields[4].element)
    await wrapper.findAll('[data-testid=grok-remove-mapping]')[1].trigger('click')
    await flushPromises()
    const remaining = wrapper.findAll('[data-testid=grok-mapping-row] input')
    expect(document.activeElement).toBe(remaining[2].element)
    expect(remaining[2].attributes('id')).toBe(fields[4].attributes('id'))
    wrapper.unmount()
  })

  it('enabling the custom base URL toggle and saving persists base_url', async () => {
    const account = buildGrokOAuthAccount({ base_url: 'https://cli-chat-proxy.grok.com/v1' })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    // 官方地址 → 开关初始为关（视同未定制）
    const toggle = wrapper.get('[data-testid="grok-custom-base-url-toggle"]')
    await toggle.trigger('click')

    const input = wrapper.get('[data-testid="grok-custom-base-url-input"]')
    await input.setValue('https://my-relay.example.com')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateAccountMock).toHaveBeenCalledTimes(1))

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.credentials?.base_url).toBe('https://my-relay.example.com')
  })

  it('accepts the official API host as a manual endpoint switch and persists it', async () => {
    const account = buildGrokOAuthAccount({ base_url: 'https://cli-chat-proxy.grok.com/v1' })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('[data-testid="grok-custom-base-url-toggle"]').trigger('click')
    await wrapper.get('[data-testid="grok-custom-base-url-input"]').setValue('https://api.x.ai/v1')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateAccountMock).toHaveBeenCalledTimes(1))

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.credentials?.base_url).toBe('https://api.x.ai/v1')
  })

  it('echoes a stored official API endpoint with the toggle on', async () => {
    const account = buildGrokOAuthAccount({ base_url: 'https://us-west-2.api.x.ai/v1' })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    const input = wrapper.get('[data-testid="grok-custom-base-url-input"]')
    expect((input.element as HTMLInputElement).value).toBe('https://us-west-2.api.x.ai/v1')
  })

  it.each([
    [0, 'https://cli-chat-proxy.grok.com/v1'],
    [1, 'https://api.x.ai/v1'],
    [2, 'https://us-east-1.api.x.ai/v1'],
    [3, 'https://us-west-2.api.x.ai/v1'],
    [4, 'https://eu-west-1.api.x.ai/v1']
  ] as const)('fills and saves OAuth endpoint preset %i as %s', async (index, url) => {
    const account = buildGrokOAuthAccount({ base_url: 'https://my-relay.example.com' })
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)

    const presets = wrapper.findAll('[data-testid="grok-base-url-preset"]')
    expect(presets).toHaveLength(5)
    await presets[index].trigger('click')
    expect(wrapper.get<HTMLInputElement>('[data-testid="grok-custom-base-url-input"]').element.value).toBe(url)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateAccountMock).toHaveBeenCalledTimes(1))
    expect(updateAccountMock.mock.calls[0]?.[1]?.credentials?.base_url).toBe(url)
    wrapper.unmount()
  })

  it('loads an existing custom base_url with the toggle on and keeps it on save', async () => {
    const account = buildGrokOAuthAccount({ base_url: 'https://my-relay.example.com' })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    const input = wrapper.get('[data-testid="grok-custom-base-url-input"]')
    expect((input.element as HTMLInputElement).value).toBe('https://my-relay.example.com')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateAccountMock).toHaveBeenCalledTimes(1))

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.credentials?.base_url).toBe('https://my-relay.example.com')
  })

  it('keeps stored header overrides intact on an untouched save', async () => {
    const account = buildGrokOAuthAccount({
      header_override_enabled: true,
      header_overrides: {
        'user-agent': 'grok-pager/0.2.93',
        'x-grok-client-identifier': 'grok-pager',
        'x-grok-client-version': '0.2.93',
        'x-xai-token-auth': 'xai-grok-cli'
      }
    })
    updateAccountMock.mockResolvedValue(account)

    const wrapper = mountModal(account)

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateAccountMock).toHaveBeenCalledTimes(1))

    const payload = updateAccountMock.mock.calls[0]?.[1]
    expect(payload?.credentials?.header_override_enabled).toBe(true)
    expect(payload?.credentials?.header_overrides).toEqual({
      'user-agent': 'grok-pager/0.2.93',
      'x-grok-client-identifier': 'grok-pager',
      'x-grok-client-version': '0.2.93',
      'x-xai-token-auth': 'xai-grok-cli'
    })
  })

  it('shows the client-tool cache switch only for Grok OAuth accounts', () => {
    const grokOAuthWrapper = mountModal(buildGrokOAuthAccount())
    expect(grokOAuthWrapper.find('[data-testid="grok-client-tool-cache-toggle"]').exists()).toBe(true)

    const grokAPIKeyWrapper = mountModal({
      ...buildGrokOAuthAccount(),
      type: 'apikey',
      credentials: { api_key: 'xai-test', base_url: 'https://api.x.ai/v1' }
    })
    expect(grokAPIKeyWrapper.find('[data-testid="grok-client-tool-cache-toggle"]').exists()).toBe(false)

    const openAIOAuthWrapper = mountModal({
      ...buildGrokOAuthAccount(),
      platform: 'openai'
    })
    expect(openAIOAuthWrapper.find('[data-testid="grok-client-tool-cache-toggle"]').exists()).toBe(false)
  })

  it.each([
    { name: 'unset', stored: undefined, initial: true, change: false, saved: true },
    { name: 'explicit opt-in', stored: true, initial: true, change: true, saved: false },
    { name: 'explicit opt-out unchanged', stored: false, initial: false, change: false, saved: false },
    { name: 'explicit opt-out re-enabled', stored: false, initial: false, change: true, saved: true },
    { name: 'malformed value', stored: 'true', initial: false, change: false, saved: false }
  ])('round-trips $name through a replacement extra payload and a fresh reopen', async ({ stored, initial, change, saved }) => {
    const key = 'grok_client_tool_cache_enabled'
    const preserved = { value: 'keep-me', flags: [true, false] }
    const account = buildGrokOAuthAccount({}, {
      custom_setting: preserved,
      ...(stored === undefined ? {} : { [key]: stored })
    })
    let record = account
    // Match UpdateAccount's non-nil extra replacement, not a per-key merge.
    updateAccountMock.mockImplementation(async (_id, payload) => {
      record = { ...record, extra: JSON.parse(JSON.stringify(payload.extra)) }
      return record
    })
    const wrapper = mountModal(account)
    const selector = '[data-testid="grok-client-tool-cache-toggle"]'
    const toggle = wrapper.get(selector)
    expect(toggle.attributes('aria-checked')).toBe(String(initial))
    if (change) await toggle.trigger('click')
    await wrapper.get('#edit-account-form').trigger('submit')
    await flushPromises()
    expect(updateAccountMock).toHaveBeenCalledTimes(1)
    expect(record.extra).toMatchObject({ [key]: saved, custom_setting: preserved })
    wrapper.unmount()

    const reopened = mountModal(record)
    expect(reopened.get(selector).attributes('aria-checked')).toBe(String(saved))
    reopened.unmount()
  })

  it('saves the selected Grok API key endpoint and replacement key', async () => {
    const account = {
      ...buildGrokOAuthAccount({ base_url: 'https://api.x.ai/v1' }),
      type: 'apikey',
      credentials_status: { has_api_key: true }
    }
    updateAccountMock.mockResolvedValue(account)
    const wrapper = mountModal(account)
    const presets = wrapper.findAll('[data-testid="grok-base-url-preset"]')
    expect(presets).toHaveLength(5)
    await presets[2].trigger('click')
    await wrapper.get('input[type="password"]').setValue('xai-replacement-fixture')

    await wrapper.get('form#edit-account-form').trigger('submit.prevent')
    await vi.waitFor(() => expect(updateAccountMock).toHaveBeenCalledTimes(1))
    const credentials = updateAccountMock.mock.calls[0]?.[1]?.credentials
    expect(credentials).toMatchObject({
      base_url: 'https://us-east-1.api.x.ai/v1',
      api_key: 'xai-replacement-fixture'
    })
    expect(credentials?.header_override_enabled).toBeUndefined()
    wrapper.unmount()
  })

  it('does not expose the Grok OAuth policy on Grok API key accounts', () => {
    const wrapper = mountModal({ ...buildGrokOAuthAccount({ api_key: 'fixture-only' }), type: 'apikey' })
    expect(wrapper.find('[data-testid="grok-client-tool-cache-toggle"]').exists()).toBe(false)
    wrapper.unmount()
  })
})
