import { describe, it, expect, vi, afterEach } from 'vitest'
import { mount } from '@vue/test-utils'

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

  it('follows catalog updates for newly registered platforms', () => {
    setPlatformCatalog({
      ...BUILTIN_PLATFORM_CATALOG,
      platforms: [...BUILTIN_PLATFORM_CATALOG.platforms, { id: 'testprov', display_name: 'Test Provider' }],
    })
    expect(hasSyncButton({ accountId: 1, platform: 'testprov' })).toBe(true)
  })
})
