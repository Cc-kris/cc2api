import { nextTick } from 'vue'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ChannelMonitor, ChannelMonitorAccountOption } from '@/api/admin/channelMonitor'
import MonitorFormDialog from '../MonitorFormDialog.vue'

const mocks = vi.hoisted(() => ({
  create: vi.fn(), update: vi.fn(), getById: vi.fn(), search: vi.fn(), showError: vi.fn(),
}))
vi.mock('@/api/admin', () => ({ adminAPI: {
  channelMonitor: { create: mocks.create, update: mocks.update },
  accounts: { getById: mocks.getById },
  channelMonitorTemplate: { list: async () => ({ items: [] }) },
} }))
vi.mock('@/api/admin/channelMonitor', () => ({ searchChannelMonitorAccounts: mocks.search }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: mocks.showError, showSuccess: vi.fn() }) }))
vi.mock('vue-i18n', async (original) => ({
  ...await original<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.resetAllMocks()
  mocks.getById.mockImplementation(async (id: number) => account(id, 'Original'))
})
afterEach(() => vi.useRealTimers())

function account(id: number, name: string): ChannelMonitorAccountOption {
  return { id, name, platform: 'anthropic', status: 'active' }
}

function monitor(overrides: Partial<ChannelMonitor> = {}): ChannelMonitor {
  return {
    id: 7, name: 'Monitor', provider: 'anthropic', mode: 'quota', account_id: 11,
    api_mode: 'chat_completions', endpoint: 'https://example.test', api_key_masked: '****',
    primary_model: 'example-model', extra_models: [], group_name: '', enabled: true,
    interval_seconds: 60, jitter_seconds: 0, last_checked_at: null, created_by: 1,
    created_at: '', updated_at: '', primary_status: '', primary_latency_ms: null,
    availability_7d: 0, extra_models_status: [], template_id: null, extra_headers: {},
    body_override_mode: 'off', body_override: null, ...overrides,
  }
}

function dialog(target: ChannelMonitor | null) {
  return mount(MonitorFormDialog, {
    props: { show: true, monitor: target },
    global: { stubs: {
      BaseDialog: { props: ['show'], emits: ['close'], template: '<div v-if="show"><button class="dialog-close" @click="$emit(\'close\')" /><slot /><slot name="footer" /></div>' },
      Toggle: true, Select: true, ModelTagInput: true, MonitorKeyPickerDialog: true,
      MonitorAdvancedRequestConfig: true, ProviderIcon: true,
    } },
  })
}

type Dialog = ReturnType<typeof dialog>
function setMode(wrapper: Dialog, mode: ChannelMonitor['mode']) {
  const button = wrapper.findAll('button[aria-pressed]').find((b) => b.text().includes(`monitorCommon.mode.${mode}`))
  if (!button) throw new Error(`Missing mode button ${mode}`)
  return button.trigger('click')
}
const submit = (wrapper: Dialog) => wrapper.get('form').trigger('submit')

function pending<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

describe('MonitorFormDialog T37', () => {
  it('ignores a slower search even if it ignores abort and keeps the selected option pinned', async () => {
    vi.useFakeTimers()
    const old = pending<{ items: ChannelMonitorAccountOption[] }>()
    mocks.search.mockReturnValueOnce(old.promise)
      .mockResolvedValueOnce({ items: [account(12, 'Newest')] })
      .mockResolvedValueOnce({ items: [account(13, 'Other')] })
    const wrapper = dialog(monitor())
    const input = wrapper.get('input[type=search]')
    await flushPromises()
    expect(wrapper.text()).toContain('Original · anthropic · #11')
    await input.setValue('old')
    await vi.advanceTimersByTimeAsync(300)
    const oldSignal: AbortSignal = mocks.search.mock.calls[0][1]
    await input.setValue('new')
    expect(oldSignal.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(300)
    old.resolve({ items: [account(99, 'Stale')] })
    await nextTick()
    expect(wrapper.text()).not.toContain('Stale')
    const newOption = wrapper.findAll('button').find((button) => button.text().includes('Newest'))!
    await newOption.trigger('click')
    await input.setValue('other')
    await vi.advanceTimersByTimeAsync(300)
    expect(wrapper.text()).toContain('Other · anthropic · #13')
    expect(wrapper.get('button[aria-pressed=true]:not([data-testid])').exists()).toBe(true)
    expect(wrapper.text()).toContain('Newest · anthropic · #12')
    await input.setValue('')
    expect(wrapper.text()).toContain('Newest · anthropic · #12')
    expect(wrapper.text()).not.toContain('Other · anthropic · #13')
    await submit(wrapper)
    expect(mocks.update).toHaveBeenCalledWith(7, expect.objectContaining({ mode: 'quota', account_id: 12 }))
  })

  it.each(['close', 'hide', 'unmount'] as const)('aborts search on %s and suppresses its error', async (action) => {
    vi.useFakeTimers()
    const inflight = pending<never>()
    mocks.search.mockReturnValue(inflight.promise)
    const wrapper = dialog(monitor())
    await wrapper.get('input[type=search]').setValue('query')
    await vi.advanceTimersByTimeAsync(300)
    const signal: AbortSignal = mocks.search.mock.calls[0][1]
    if (action === 'close') await wrapper.get('.dialog-close').trigger('click')
    if (action === 'hide') await wrapper.setProps({ show: false })
    if (action === 'unmount') wrapper.unmount()
    expect(signal.aborted).toBe(true)
    inflight.reject(new Error('late error'))
    await vi.advanceTimersByTimeAsync(0)
    expect(mocks.showError).not.toHaveBeenCalled()
  })

  it('does not show abort/cancel as errors, but does report a current search failure', async () => {
    vi.useFakeTimers()
    mocks.search.mockRejectedValueOnce({ name: 'AbortError' }).mockRejectedValueOnce({ name: 'CanceledError' }).mockRejectedValueOnce(new Error('search failure'))
    const wrapper = dialog(monitor())
    for (const q of ['abort', 'cancel', 'error']) {
      await wrapper.get('input[type=search]').setValue(q)
      await vi.advanceTimersByTimeAsync(300)
    }
    expect(mocks.showError).toHaveBeenCalledTimes(1)
    expect(mocks.showError).toHaveBeenCalledWith('search failure')
  })

  it('omits an unchanged quota binding and allows explicit unlink of a passive binding', async () => {
    const unchanged = dialog(monitor())
    await submit(unchanged)
    expect(mocks.update.mock.calls[0][1]).not.toHaveProperty('account_id')
    const passive = dialog(monitor({ mode: 'passive' }))
    await passive.findAll('button').find((button) => button.text() === 'monitorCommon.account.clear')!.trigger('click')
    await submit(passive)
    expect(mocks.update.mock.calls[1][1]).toHaveProperty('account_id', null)
  })

  it.each(['active', 'passive'] as const)('serializes null on quota to %s', async (mode) => {
    const wrapper = dialog(monitor())
    await setMode(wrapper, mode)
    await submit(wrapper)
    expect(mocks.update).toHaveBeenCalledWith(7, expect.objectContaining({ mode, account_id: null }))
  })

  it('resets mode, account and quota placeholder when switching Antigravity platforms', async () => {
    const left = dialog(monitor({ provider: 'antigravity', primary_model: 'quota' }))
    await left.get('[data-testid=monitor-provider-anthropic]').trigger('click')
    expect((left.get('[data-testid=monitor-primary-model]').element as HTMLInputElement).value).toBe('')
    await left.get('[data-testid=monitor-primary-model]').setValue('actual-model')
    await submit(left)
    expect(mocks.update).toHaveBeenCalledWith(7, expect.objectContaining({ mode: 'active', account_id: null, primary_model: 'actual-model' }))

    const entered = dialog(monitor({ mode: 'active' }))
    await entered.get('[data-testid=monitor-provider-antigravity]').trigger('click')
    expect(entered.text()).toContain('monitorCommon.mode.quota')
    expect(entered.text()).not.toContain('monitorCommon.mode.active')
    expect((entered.get('#monitor-account-id').element as HTMLInputElement).value).toBe('')
    await submit(entered)
    expect(mocks.update).toHaveBeenCalledTimes(1)
    expect(mocks.showError).toHaveBeenCalledWith('monitorCommon.account.required')
    await entered.get('#monitor-account-id').setValue('21')
    await submit(entered)
    expect(mocks.update).toHaveBeenLastCalledWith(7, expect.objectContaining({ provider: 'antigravity', mode: 'quota', account_id: 21 }))
  })

  it.each(['', '0', '-1', '1.5'])('rejects invalid quota binding %j', async (id) => {
    const wrapper = dialog(monitor())
    await wrapper.get('#monitor-account-id').setValue(id)
    await submit(wrapper)
    expect(mocks.update).not.toHaveBeenCalled()
    expect(mocks.showError).toHaveBeenCalledWith('monitorCommon.account.required')
  })

  it('omits the account when creating active mode', async () => {
    const wrapper = dialog(null)
    await wrapper.get('input[type=text]').setValue('New')
    await wrapper.get('[data-testid=monitor-endpoint]').setValue('https://example.test')
    await wrapper.get('[data-testid=monitor-primary-model]').setValue('example-model')
    await wrapper.get('input[type=password]').setValue('example')
    await submit(wrapper)
    await flushPromises()
    expect(mocks.create).toHaveBeenCalledTimes(1)
    expect(mocks.create.mock.calls[0][0]).not.toHaveProperty('account_id')
  })
})
