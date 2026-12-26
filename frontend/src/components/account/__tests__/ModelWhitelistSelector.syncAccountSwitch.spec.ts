import { describe, it, expect, vi, afterEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

// Synthetic fixtures only. No network, no real provider.
const { showSuccess, showInfo, showError } = vi.hoisted(() => ({
  showSuccess: vi.fn(),
  showInfo: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess, showInfo }),
}))

vi.mock('@/api/admin/accounts', () => ({
  accountsAPI: { syncUpstreamModels: vi.fn() },
  getAntigravityDefaultModelMapping: vi.fn(),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => params?.message ? `${key}:${params.message}` : key }),
  }
})

import ModelWhitelistSelector from '../ModelWhitelistSelector.vue'
import { accountsAPI } from '@/api/admin/accounts'

afterEach(() => {
  vi.mocked(accountsAPI.syncUpstreamModels).mockReset()
  showSuccess.mockReset()
  showInfo.mockReset()
  showError.mockReset()
})

// The label switches to the loading text while a sync is pending, so match both.
const findSyncButton = (wrapper: ReturnType<typeof mount>) =>
  wrapper.findAll('button').find(b => ['admin.accounts.syncUpstreamModels', 'admin.accounts.syncUpstreamModelsLoading'].includes(b.text()))!

describe('ModelWhitelistSelector sync across an account switch', () => {
  it('does not toast or emit a result after the selector unmounts', async () => {
    const sync = vi.mocked(accountsAPI.syncUpstreamModels)
    let resolveSync!: (value: { models: string[] }) => void
    sync.mockImplementationOnce(() => new Promise(resolve => { resolveSync = resolve }))

    const wrapper = mount(ModelWhitelistSelector, {
      props: { accountId: 47, modelValue: [] },
      global: { stubs: { ModelIcon: true } },
    })
    await findSyncButton(wrapper).trigger('click')
    expect(sync.mock.calls).toEqual([[47]])
    wrapper.unmount()
    resolveSync({ models: ['stale-upstream'] })
    await flushPromises()

    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    expect(showSuccess).not.toHaveBeenCalled()
    expect(showInfo).not.toHaveBeenCalled()
    expect(showError).not.toHaveBeenCalled()
  })

  it('drops an upstream sync reply for the previous account instead of merging it into the new draft', async () => {
    const sync = vi.mocked(accountsAPI.syncUpstreamModels)
    let resolveSync!: (value: { models: string[] }) => void
    sync.mockImplementationOnce(() => new Promise(resolve => { resolveSync = resolve }))

    const wrapper = mount(ModelWhitelistSelector, {
      props: { accountId: 47, platform: 'openai', modelValue: ['draft-for-47'] },
      global: { stubs: { ModelIcon: true } },
    })
    try {
      await findSyncButton(wrapper).trigger('click')
      await flushPromises()
      expect(sync.mock.calls).toEqual([[47]])

      // The modal moves to account 48 and its own draft while account 47's sync is still pending.
      await wrapper.setProps({ accountId: 48, modelValue: ['draft-for-48'] })
      await flushPromises()

      resolveSync({ models: ['upstream-model-47'] })
      await flushPromises()

      expect(wrapper.emitted('update:modelValue')).toBeUndefined()
      expect(wrapper.emitted('synced')).toBeUndefined()
      expect(showSuccess).not.toHaveBeenCalled()
      expect(showInfo).not.toHaveBeenCalled()
    } finally {
      wrapper.unmount()
    }
  })

  it('deduplicates rapid sync clicks while a request is already in flight', async () => {
    const sync = vi.mocked(accountsAPI.syncUpstreamModels)
    let resolveSync!: (value: { models: string[] }) => void
    sync.mockImplementationOnce(() => new Promise(resolve => { resolveSync = resolve }))

    const wrapper = mount(ModelWhitelistSelector, {
      props: { accountId: 47, platform: 'grok', modelValue: ['draft-47'] },
      global: { stubs: { ModelIcon: true } },
    })
    try {
      const btn = findSyncButton(wrapper)
      await btn.trigger('click')
      await btn.trigger('click')
      expect(sync.mock.calls).toEqual([[47]])
      expect(findSyncButton(wrapper).attributes('disabled')).toBeDefined()

      resolveSync({ models: ['grok-4.7'] })
      await flushPromises()

      expect(wrapper.emitted('update:modelValue')).toEqual([[['draft-47', 'grok-4.7']]])
      expect(wrapper.emitted('synced')).toHaveLength(1)
      expect(findSyncButton(wrapper).attributes('disabled')).toBeUndefined()
    } finally {
      wrapper.unmount()
    }
  })

  it('still merges a sync reply into the same account draft after a same-account prop refresh', async () => {
    const sync = vi.mocked(accountsAPI.syncUpstreamModels)
    let resolveSync!: (value: { models: string[] }) => void
    sync.mockImplementationOnce(() => new Promise(resolve => { resolveSync = resolve }))

    const wrapper = mount(ModelWhitelistSelector, {
      props: { accountId: 47, platform: 'openai', modelValue: ['draft-for-47'] },
      global: { stubs: { ModelIcon: true } },
    })
    try {
      await findSyncButton(wrapper).trigger('click')
      await flushPromises()
      await wrapper.setProps({ modelValue: ['draft-for-47', 'typed-after-click'] })
      resolveSync({ models: ['upstream-model-47'] })
      await flushPromises()

      expect(wrapper.emitted('update:modelValue')).toEqual([
        [['draft-for-47', 'typed-after-click', 'upstream-model-47']],
      ])
      expect(showSuccess).toHaveBeenCalledTimes(1)
    } finally {
      wrapper.unmount()
    }
  })

  it('ignores a stale rejection from an A→B→A round trip and keeps the newer A sync pending', async () => {
    const sync = vi.mocked(accountsAPI.syncUpstreamModels)
    const pending: Array<{ resolve: (v: { models: string[] }) => void; reject: (e: Error) => void }> = []
    sync.mockImplementation(() => new Promise((resolve, reject) => { pending.push({ resolve, reject }) }))

    const wrapper = mount(ModelWhitelistSelector, {
      props: { accountId: 47, platform: 'openai', modelValue: ['draft-47'] },
      global: { stubs: { ModelIcon: true } },
    })
    try {
      await findSyncButton(wrapper).trigger('click')
      await flushPromises()
      await wrapper.setProps({ accountId: 48, modelValue: ['draft-48'] })
      await flushPromises()
      await wrapper.setProps({ accountId: 47, modelValue: ['draft-47-back'] })
      await flushPromises()
      await findSyncButton(wrapper).trigger('click')
      await flushPromises()
      expect(sync.mock.calls).toEqual([[47], [47]])

      // Request 1 (the first A sync) fails after the round trip. It must not toast or clear request 2.
      pending[0].reject(new Error('stale upstream failure'))
      await flushPromises()
      expect(showError).not.toHaveBeenCalled()
      expect(findSyncButton(wrapper).attributes('disabled')).toBeDefined()

      // Request 2 is the only one that may apply its result to the current A draft.
      pending[1].resolve({ models: ['fresh-upstream'] })
      await flushPromises()
      expect(wrapper.emitted('update:modelValue')).toEqual([[['draft-47-back', 'fresh-upstream']]])
      expect(showSuccess).toHaveBeenCalledTimes(1)
      expect(findSyncButton(wrapper).attributes('disabled')).toBeUndefined()
    } finally {
      wrapper.unmount()
    }
  })

  it('shows sanitized backend error message from plain API error object, allows retry, and clears error on success', async () => {
    const sync = vi.mocked(accountsAPI.syncUpstreamModels)
    sync.mockRejectedValueOnce({ status: 502, message: 'Upstream returned HTTP 503' })
    sync.mockResolvedValueOnce({ models: ['gpt-5.4'] })

    const wrapper = mount(ModelWhitelistSelector, {
      props: { accountId: 47, platform: 'openai', modelValue: [] },
      global: { stubs: { ModelIcon: true } },
    })
    try {
      await findSyncButton(wrapper).trigger('click')
      await flushPromises()

      expect(wrapper.get('[data-testid="upstream-sync-error"]').text()).toContain('Upstream returned HTTP 503')
      expect(showError).toHaveBeenCalledWith('admin.accounts.syncUpstreamModelsError:Upstream returned HTTP 503')
      expect(findSyncButton(wrapper).attributes('disabled')).toBeUndefined()

      await findSyncButton(wrapper).trigger('click')
      await flushPromises()

      expect(wrapper.find('[data-testid="upstream-sync-error"]').exists()).toBe(false)
      expect(wrapper.emitted('update:modelValue')).toEqual([[['gpt-5.4']]])
    } finally {
      wrapper.unmount()
    }
  })
})
