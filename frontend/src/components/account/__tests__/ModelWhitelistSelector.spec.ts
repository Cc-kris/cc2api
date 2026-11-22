import { describe, it, expect, vi, afterEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('@/api/admin/accounts', () => ({
  accountsAPI: { syncUpstreamModels: vi.fn() },
  getAntigravityDefaultModelMapping: vi.fn(),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

import ModelWhitelistSelector from '../ModelWhitelistSelector.vue'
import { accountsAPI } from '@/api/admin/accounts'
import {
  BUILTIN_PLATFORM_CATALOG,
  resetPlatformCatalog,
  setPlatformCatalog,
} from '@/constants/platformCatalog'

afterEach(() => resetPlatformCatalog())

function hasSyncButton(props: Record<string, unknown>): boolean {
  const w = mount(ModelWhitelistSelector, {
    props: { modelValue: [], ...props },
    global: { stubs: { ModelIcon: true } },
  })
  return w.findAll('button').some(b => b.text() === 'admin.accounts.syncUpstreamModels')
}

describe('ModelWhitelistSelector upstream sync availability', () => {
  it('shows sync for registered platforms (including ollama)', () => {
    expect(hasSyncButton({ accountId: 1, platform: 'grok' })).toBe(true)
    expect(hasSyncButton({ accountId: 1, platform: 'ollama' })).toBe(true)
  })

  it('hides sync for unregistered platforms', () => {
    expect(hasSyncButton({ accountId: 1, platform: 'unknown-provider' })).toBe(false)
  })

  it('shows sync when any listed platform is registered', () => {
    expect(hasSyncButton({ accountId: 1, platforms: ['unknown-provider', 'anthropic'] })).toBe(true)
  })

  it('hides sync without an account id', () => {
    expect(hasSyncButton({ platform: 'openai' })).toBe(false)
  })

  it('enables the sync action on the mounted selector when its platform is registered', async () => {
    const sync = vi.mocked(accountsAPI.syncUpstreamModels)
    sync.mockResolvedValueOnce({ models: [' fixture-model ', 'existing-draft', 'fixture-model', ' '] })
    const wrapper = mount(ModelWhitelistSelector, {
      props: { accountId: 47, platform: 'testprov', modelValue: ['existing-draft'] },
      global: { stubs: { ModelIcon: true } },
    })
    const findSync = () => wrapper.findAll('button').find(b => b.text() === 'admin.accounts.syncUpstreamModels')
    try {
      expect(findSync()).toBeUndefined()
      expect(sync).not.toHaveBeenCalled()
      setPlatformCatalog({
        ...BUILTIN_PLATFORM_CATALOG,
        platforms: [...BUILTIN_PLATFORM_CATALOG.platforms, { id: 'testprov', display_name: 'Test Provider' }],
      })
      await wrapper.vm.$nextTick()
      await findSync()!.trigger('click')
      await flushPromises()
      expect(sync.mock.calls).toEqual([[47]])
      expect(wrapper.emitted('update:modelValue')).toEqual([[['existing-draft', 'fixture-model']]])
    } finally {
      wrapper.unmount()
      sync.mockReset()
    }
  })
})
