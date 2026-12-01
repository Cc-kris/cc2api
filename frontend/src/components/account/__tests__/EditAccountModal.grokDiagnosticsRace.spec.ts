import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { Account, GrokModelDiagnostics } from '@/types'
import type { SyncUpstreamModelsResult } from '@/api/admin/accounts'

const api = vi.hoisted(() => ({
  getById: vi.fn(),
  syncUpstreamModels: vi.fn(),
  fetchUpstreamModels: vi.fn(),
  update: vi.fn(),
  checkMixedChannelRisk: vi.fn(),
  getAntigravityDefaultModelMapping: vi.fn(),
  updateGrokMediaEligibility: vi.fn(),
  getGrokMediaEligibility: vi.fn(),
}))

// Every module the modal and its children touch is mocked. Any unmocked call fails the test
// instead of reaching the network.
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn(), showWarning: vi.fn() })
}))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ isSimpleMode: true })
}))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      update: api.update,
      checkMixedChannelRisk: api.checkMixedChannelRisk,
      fetchUpstreamModels: api.fetchUpstreamModels,
      updateGrokMediaEligibility: api.updateGrokMediaEligibility,
      getGrokMediaEligibility: api.getGrokMediaEligibility,
    },
    settings: {
      getWebSearchEmulationConfig: vi.fn().mockResolvedValue({ enabled: false, providers: [] }),
      getSettings: vi.fn().mockResolvedValue({}),
    },
    tlsFingerprintProfiles: { list: vi.fn().mockResolvedValue([]) },
  }
}))
vi.mock('@/api/admin/accounts', () => ({
  getById: api.getById,
  syncUpstreamModels: api.syncUpstreamModels,
  getAntigravityDefaultModelMapping: api.getAntigravityDefaultModelMapping,
  accountsAPI: {
    fetchUpstreamModels: api.fetchUpstreamModels,
    syncUpstreamModels: api.syncUpstreamModels,
  },
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } }) }
})

import EditAccountModal from '../EditAccountModal.vue'

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /><slot name="footer" /></div>',
})

function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(res => { resolve = res })
  return { promise, resolve }
}

// Fixed clock: fetched_at is in the past relative to the fake "now" and expires_at is far in the future,
// so the panel stays in the fresh state with no timer-driven drift.
const FAKE_NOW = new Date('2026-11-23T12:00:00Z')
const FETCHED_AT = '2026-11-23T00:00:00Z'
const EXPIRES_AT = '2099-01-01T00:00:00Z'

function diag(models: string[]): GrokModelDiagnostics {
  return {
    state: 'fresh',
    source: 'upstream',
    endpoint: 'https://synthetic.invalid/v1',
    fetched_at: FETCHED_AT,
    expires_at: EXPIRES_AT,
    last_attempt: { status: 'success', started_at: FETCHED_AT, finished_at: FETCHED_AT },
    models,
    mappings: [],
  }
}

function makeAccount(id: number, mapping: Record<string, string>, updatedAt: string): Account {
  return {
    id,
    name: `Grok ${id}`,
    notes: '',
    platform: 'grok',
    type: 'apikey',
    credentials: { model_mapping: mapping },
    credentials_status: { has_api_key: true },
    proxy_id: null,
    concurrency: 1,
    priority: 1,
    status: 'active',
    error_message: null,
    last_used_at: null,
    group_ids: [],
    expires_at: null,
    auto_pause_on_expired: false,
    created_at: '2026-11-19T12:00:00Z',
    updated_at: updatedAt,
    schedulable: true,
    rate_limited_at: null,
    rate_limit_reset_at: null,
    overload_until: null,
    temp_unschedulable_until: null,
    temp_unschedulable_reason: null,
    session_window_start: null,
    session_window_end: null,
    session_window_status: null,
  }
}

const wrappers: Array<VueWrapper<unknown>> = []

function mountModal(account: Account, stubWhitelistSelector = true) {
  const stubs: Record<string, unknown> = {
    BaseDialog: BaseDialogStub,
    Select: true,
    Icon: true,
    ProxySelector: true,
    GroupSelector: true,
    ModelIcon: true,
  }
  if (stubWhitelistSelector) stubs.ModelWhitelistSelector = true
  const wrapper = mount(EditAccountModal, {
    props: { show: true, account, proxies: [], groups: [] },
    global: { stubs },
  }) as unknown as VueWrapper<unknown>
  wrappers.push(wrapper)
  return wrapper
}

function mappingTargetInput(wrapper: VueWrapper<unknown>) {
  return wrapper.get('[data-testid=grok-mapping-row]').findAll<HTMLInputElement>('input')[1]
}

describe('AC67 synthetic: diagnostics generation vs sync, mapping draft (mounted EditAccountModal)', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['Date'] })
    vi.setSystemTime(FAKE_NOW)
    for (const fn of Object.values(api)) fn.mockReset()
    api.checkMixedChannelRisk.mockResolvedValue({ has_risk: false })
    api.getGrokMediaEligibility.mockResolvedValue({ account_id: 0, mode: 'auto', eligible: false, reason: 'synthetic' })
  })

  afterEach(() => {
    while (wrappers.length) wrappers.pop()?.unmount()
    vi.useRealTimers()
  })

  it('round-trips Grok aliases and identity rows together when saving an unrelated edit', async () => {
    const mapping = { Alias: 'grok-target', 'grok-direct': 'grok-direct' }
    const account = makeAccount(1, mapping, '2026-11-19T12:00:00Z')
    api.getById.mockResolvedValue({ grok_model_diagnostics: diag([]) })
    api.update.mockResolvedValue(account)
    const wrapper = mountModal(account)
    await flushPromises()

    expect(wrapper.get('[data-testid=grok-mode-mapping]').attributes('aria-pressed')).toBe('true')
    const rows = wrapper.findAll('[data-testid=grok-mapping-row]')
    expect(Object.fromEntries(rows.map(row => row.findAll<HTMLInputElement>('input').map(input => input.element.value)))).toEqual(mapping)

    await wrapper.get('[data-tour=edit-account-form-name]').setValue('Renamed fixture')
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    expect(api.update).toHaveBeenCalledWith(1, expect.objectContaining({
      name: 'Renamed fixture',
      credentials: expect.objectContaining({ model_mapping: mapping }),
    }))
  })

  it('renders account B after a late sync reply for account A and calls sync once with id 1', async () => {
    const syncA = deferred<SyncUpstreamModelsResult>()
    api.getById.mockImplementation(async (id: number) => ({
      grok_model_diagnostics: diag([id === 2 ? 'read-B' : 'read-A']),
    }))
    api.syncUpstreamModels.mockReturnValueOnce(syncA.promise)
    const wrapper = mountModal(makeAccount(1, { Alias: 'a' }, '2026-11-19T12:00:00Z'))
    await flushPromises()
    await wrapper.get('[data-testid=sync-grok-catalog]').trigger('click')
    await wrapper.setProps({ account: makeAccount(2, { Alias: 'b' }, '2026-11-19T12:00:00Z') })
    await flushPromises()
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('read-B')
    syncA.resolve({ discovery_source: 'upstream', models: [], grok_model_diagnostics: diag(['sync-A']) })
    await flushPromises()
    const text = wrapper.get('[data-testid=grok-model-diagnostics]').text()
    expect(text).toContain('read-B')
    expect(text).not.toContain('sync-A')
    expect(api.syncUpstreamModels).toHaveBeenCalledTimes(1)
    expect(api.syncUpstreamModels).toHaveBeenCalledWith(1, expect.any(AbortSignal))
  })

  it('ignores a second sync click while the first is pending', async () => {
    const first = deferred<SyncUpstreamModelsResult>()
    api.getById.mockResolvedValue({ grok_model_diagnostics: diag([]) })
    api.syncUpstreamModels.mockReturnValueOnce(first.promise)
    const wrapper = mountModal(makeAccount(1, {}, '2026-11-19T12:00:00Z'))
    await flushPromises()
    await wrapper.get('[data-testid=sync-grok-catalog]').trigger('click')
    await wrapper.get('[data-testid=sync-grok-catalog]').trigger('click')
    expect(api.syncUpstreamModels).toHaveBeenCalledTimes(1)
    expect(api.syncUpstreamModels).toHaveBeenCalledWith(1, expect.any(AbortSignal))
    first.resolve({ discovery_source: 'upstream', models: [], grok_model_diagnostics: diag(['x']) })
    await flushPromises()
    expect(api.syncUpstreamModels).toHaveBeenCalledTimes(1)
  })

  it('keeps the pending sync valid across mode switches and preserves a draft typed before the switch', async () => {
    const sync = deferred<SyncUpstreamModelsResult>()
    api.getById.mockResolvedValue({ grok_model_diagnostics: diag([]) })
    api.syncUpstreamModels.mockReturnValueOnce(sync.promise)
    const wrapper = mountModal(makeAccount(1, { Alias: 'saved' }, '2026-11-19T12:00:00Z'))
    await flushPromises()
    await wrapper.get('[data-testid=grok-mode-mapping]').trigger('click')
    await mappingTargetInput(wrapper).setValue('draft-target')
    await wrapper.get('[data-testid=sync-grok-catalog]').trigger('click')
    await wrapper.get('[data-testid=grok-mode-whitelist]').trigger('click')
    await wrapper.get('[data-testid=grok-mode-mapping]').trigger('click')
    sync.resolve({ discovery_source: 'upstream', models: [], grok_model_diagnostics: diag(['synced-model']) })
    await flushPromises()
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('synced-model')
    expect(mappingTargetInput(wrapper).element.value).toBe('draft-target')
    expect(api.syncUpstreamModels).toHaveBeenCalledTimes(1)
  })

  it('preserves a newer draft when the saved account is read back into the mounted editor', async () => {
    const saved = makeAccount(1, { Alias: 'saved' }, '2026-11-19T12:00:00Z')
    const save = deferred<Account>()
    api.getById.mockResolvedValue({ grok_model_diagnostics: diag(['kept-model']) })
    api.update.mockReturnValueOnce(save.promise)
    const wrapper = mountModal(saved)
    await flushPromises()
    await mappingTargetInput(wrapper).setValue('submitted-draft')
    await wrapper.get('form#edit-account-form').trigger('submit')
    await flushPromises()
    expect(api.update).toHaveBeenCalledTimes(1)
    expect(api.update).toHaveBeenCalledWith(1, expect.objectContaining({
      credentials: expect.objectContaining({ model_mapping: { Alias: 'submitted-draft' } }),
    }))

    await mappingTargetInput(wrapper).setValue('newer-unsaved-draft')
    const updated = makeAccount(1, { Alias: 'submitted-draft' }, '2026-11-23T12:00:00Z')
    save.resolve(updated)
    await flushPromises()
    expect(wrapper.emitted('updated')).toEqual([[updated]])
    await wrapper.setProps({ account: updated })
    await flushPromises()
    expect(api.syncUpstreamModels).not.toHaveBeenCalled()
    expect(api.fetchUpstreamModels).not.toHaveBeenCalled()
    expect(mappingTargetInput(wrapper).element.value).toBe('newer-unsaved-draft')
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('kept-model')
  })

  it('sends no diagnostics, sync, eligibility or upstream fetch request for a non-Grok account in the mounted editor', async () => {
    const openai = { ...makeAccount(7, {}, '2026-11-19T12:00:00Z'), platform: 'openai' as const, type: 'oauth' as const }
    const wrapper = mountModal(openai)
    await flushPromises()
    expect(wrapper.find('[data-testid=grok-model-diagnostics]').exists()).toBe(false)
    expect(api.getById).not.toHaveBeenCalled()
    expect(api.syncUpstreamModels).not.toHaveBeenCalled()
    expect(api.fetchUpstreamModels).not.toHaveBeenCalled()
    expect(api.getGrokMediaEligibility).not.toHaveBeenCalled()
  })

  it('keeps Grok ModelWhitelistSelector mounted across mode switches, deduplicates sync, and refreshes diagnostics', async () => {
    const sync = deferred<SyncUpstreamModelsResult>()
    api.getById.mockResolvedValue({ grok_model_diagnostics: diag(['initial-model']) })
    api.syncUpstreamModels.mockReturnValueOnce(sync.promise)
    const wrapper = mountModal(makeAccount(1, { 'grok-4.6': 'grok-4.6' }, '2026-11-19T12:00:00Z'), false)
    await flushPromises()

    const whitelistPanel = wrapper.get('[data-testid=grok-whitelist-panel]')
    const syncBtn = whitelistPanel.findAll('button').find(b => b.text() === 'admin.accounts.syncUpstreamModels')
    expect(syncBtn, 'Grok whitelist selector should expose upstream sync for persisted accounts').toBeTruthy()

    await syncBtn!.trigger('click')
    await syncBtn!.trigger('click')
    expect(api.syncUpstreamModels).toHaveBeenCalledTimes(1)
    expect(api.syncUpstreamModels).toHaveBeenCalledWith(1)

    // Switch to mapping and back while whitelist sync is pending: selector stays mounted.
    await wrapper.get('[data-testid=grok-mode-mapping]').trigger('click')
    await wrapper.get('[data-testid=grok-mode-whitelist]').trigger('click')

    sync.resolve({
      discovery_source: 'upstream',
      models: ['grok-4.7-wl'],
      grok_model_diagnostics: diag(['grok-4.7-wl']),
    })
    await flushPromises()

    expect(whitelistPanel.text()).toContain('grok-4.7-wl')
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('grok-4.7-wl')
  })

  it('keeps sync version separate from diagnostics generation across same-account save and drops stale whitelist sync after account switch', async () => {
    const sync1 = deferred<SyncUpstreamModelsResult>()
    const syncA = deferred<SyncUpstreamModelsResult>()
    api.getById.mockImplementation(async (id: number) => ({
      grok_model_diagnostics: diag([id === 2 ? 'read-B' : 'read-A']),
    }))
    api.syncUpstreamModels
      .mockReturnValueOnce(sync1.promise)
      .mockReturnValueOnce(syncA.promise)

    const account1 = makeAccount(1, { 'grok-4.6': 'grok-4.6' }, '2026-11-19T12:00:00Z')
    const wrapper = mountModal(account1, false)
    await flushPromises()

    const whitelistPanel = wrapper.get('[data-testid=grok-whitelist-panel]')
    const findWlSync = () => whitelistPanel.findAll('button').find(b =>
      ['admin.accounts.syncUpstreamModels', 'admin.accounts.syncUpstreamModelsLoading'].includes(b.text())
    )!

    // Start whitelist sync on account 1, then refresh same account (bumps grokMappingRequestVersion).
    await findWlSync().trigger('click')
    await wrapper.setProps({ account: makeAccount(1, { 'grok-4.6': 'grok-4.6' }, '2026-11-23T12:00:00Z') })
    await flushPromises()

    sync1.resolve({ discovery_source: 'upstream', models: ['grok-after-save'], grok_model_diagnostics: diag(['grok-after-save']) })
    await flushPromises()
    expect(whitelistPanel.text()).toContain('grok-after-save')
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('grok-after-save')

    // Now start another whitelist sync on account 1, then switch to account 2 before it settles.
    await findWlSync().trigger('click')
    await wrapper.setProps({ account: makeAccount(2, { 'grok-b': 'grok-b' }, '2026-11-23T12:00:00Z') })
    await flushPromises()
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('read-B')

    syncA.resolve({ discovery_source: 'upstream', models: ['stale-from-1'], grok_model_diagnostics: diag(['stale-from-1']) })
    await flushPromises()
    expect(wrapper.get('[data-testid=grok-whitelist-panel]').text()).not.toContain('stale-from-1')
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('read-B')
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).not.toContain('stale-from-1')
  })

  it('does not let a diagnostics read started before a whitelist sync overwrite the synced snapshot', async () => {
    const readOld = deferred<unknown>()
    api.getById.mockReturnValueOnce(readOld.promise)
    api.syncUpstreamModels.mockResolvedValueOnce({
      discovery_source: 'upstream',
      models: ['synced-model'],
      grok_model_diagnostics: diag(['synced-model']),
    })
    const wrapper = mountModal(makeAccount(1, { 'grok-4.6': 'grok-4.6' }, '2026-11-19T12:00:00Z'), false)
    await flushPromises()
    expect(api.getById).toHaveBeenCalledTimes(1)

    const whitelistPanel = wrapper.get('[data-testid=grok-whitelist-panel]')
    const syncBtn = whitelistPanel.findAll('button').find(b => b.text() === 'admin.accounts.syncUpstreamModels')
    expect(syncBtn, 'Grok whitelist selector should expose upstream sync for persisted accounts').toBeTruthy()
    await syncBtn!.trigger('click')
    await flushPromises()
    expect(api.syncUpstreamModels).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-testid=grok-model-diagnostics]').text()).toContain('synced-model')

    // The read that was still in flight for the same account resolves last and must be discarded.
    readOld.resolve({ grok_model_diagnostics: diag(['stale-read']) })
    await flushPromises()
    const text = wrapper.get('[data-testid=grok-model-diagnostics]').text()
    expect(text).toContain('synced-model')
    expect(text).not.toContain('stale-read')
    expect(api.getById).toHaveBeenCalledTimes(1)
  })

  it('sends no requests and hides sync controls for a preview/unsaved Grok account (id 0)', async () => {
    const preview = makeAccount(0, {}, '2026-11-19T12:00:00Z')
    const wrapper = mountModal(preview, false)
    await flushPromises()

    expect(wrapper.find('[data-testid=grok-model-diagnostics]').exists()).toBe(false)
    expect(wrapper.find('[data-testid=grok-add-upstream-mappings]').exists()).toBe(false)
    const whitelistButtons = wrapper.get('[data-testid=grok-whitelist-panel]').findAll('button').map(b => b.text())
    expect(whitelistButtons).not.toContain('admin.accounts.syncUpstreamModels')
    expect(api.getById).not.toHaveBeenCalled()
    expect(api.syncUpstreamModels).not.toHaveBeenCalled()
    expect(api.fetchUpstreamModels).not.toHaveBeenCalled()
  })
})
