import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import VersionBadge from '../VersionBadge.vue'

const { listRollbackVersions, rollback, performUpdate, restartService, clearVersionCache, fetchVersion, appState } =
  vi.hoisted(() => ({
    listRollbackVersions: vi.fn(),
    rollback: vi.fn(),
    performUpdate: vi.fn(),
    restartService: vi.fn(),
    clearVersionCache: vi.fn(),
    fetchVersion: vi.fn(),
    appState: {
      buildType: 'release'
    }
  }))

vi.mock('@/api/admin/system', () => ({
  listRollbackVersions,
  rollback,
  performUpdate,
  restartService
}))

vi.mock('@/stores', () => ({
  useAuthStore: () => ({ isAdmin: true }),
  useAppStore: () => ({
    versionLoading: false,
    currentVersion: '0.3.28',
    latestVersion: '0.3.28',
    hasUpdate: false,
    releaseInfo: {
      name: 'v0.3.28',
      body: '',
      published_at: '2026-07-09T00:00:00Z',
      html_url: 'https://github.com/Wei-Shaw/sub2api/releases/tag/v0.3.28'
    },
    get buildType() {
      return appState.buildType
    },
    fetchVersion,
    clearVersionCache
  })
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copied: false,
    copyToClipboard: vi.fn()
  })
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key
  })
}))

describe('VersionBadge rollback flow', () => {
  beforeEach(() => {
    appState.buildType = 'release'
    listRollbackVersions.mockReset()
    rollback.mockReset()
    performUpdate.mockReset()
    restartService.mockReset()
    clearVersionCache.mockReset()
    fetchVersion.mockReset()
  })

  it('lists up to 3 releases, confirms rollback, and shows restart prompt', async () => {
    listRollbackVersions.mockResolvedValue({
      versions: [
        { version: '0.3.27', published_at: '2026-07-08T00:00:00Z', html_url: 'https://example.com/27' },
        { version: '0.3.26', published_at: '2026-07-07T00:00:00Z', html_url: 'https://example.com/26' },
        { version: '0.3.25', published_at: '2026-07-06T00:00:00Z', html_url: 'https://example.com/25' },
        { version: '0.3.24', published_at: '2026-07-05T00:00:00Z', html_url: 'https://example.com/24' }
      ]
    })
    rollback.mockResolvedValue({ message: 'ok', need_restart: true })

    const wrapper = mount(VersionBadge, {
      global: { stubs: { Icon: true, transition: false } }
    })

    await wrapper.get('button').trigger('click')
    await wrapper.get('[data-test="rollback-toggle"]').trigger('click')
    await flushPromises()

    expect(listRollbackVersions).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-test="rollback-version-0.3.27"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="rollback-version-0.3.26"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="rollback-version-0.3.25"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="rollback-version-0.3.24"]').exists()).toBe(false)

    await wrapper.get('[data-test="rollback-version-0.3.27"]').trigger('click')
    await flushPromises()

    // First click enters confirm step
    await wrapper.get('[data-test="rollback-submit"]').trigger('click')
    expect(rollback).not.toHaveBeenCalled()

    // Second click executes rollback
    await wrapper.get('[data-test="rollback-submit"]').trigger('click')
    await flushPromises()

    expect(rollback).toHaveBeenCalledWith('0.3.27')
    expect(clearVersionCache).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('version.rollbackComplete')
    expect(wrapper.text()).toContain('version.restartRequired')
  })

  it('shows source build hint without fetching rollback versions', async () => {
    appState.buildType = 'source'

    const wrapper = mount(VersionBadge, {
      global: { stubs: { Icon: true, transition: false } }
    })

    await wrapper.get('button').trigger('click')
    await wrapper.get('[data-test="rollback-toggle"]').trigger('click')
    await flushPromises()

    expect(listRollbackVersions).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('version.rollbackSourceHint')
  })
})
