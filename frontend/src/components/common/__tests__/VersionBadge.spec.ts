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
      buildType: 'release',
      hasUpdate: false,
      latestVersion: '0.3.28'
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
    get latestVersion() {
      return appState.latestVersion
    },
    get hasUpdate() {
      return appState.hasUpdate
    },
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
    appState.hasUpdate = false
    appState.latestVersion = '0.3.28'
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

    // Manual script command must reference Cc-kris/cc2api
    expect(wrapper.text()).toContain('https://raw.githubusercontent.com/Cc-kris/cc2api/v0.3.27/deploy/install.sh')
    // Switch to Docker tab and assert ghcr.io/cc-kris/cc2api image
    const dockerTab = wrapper.findAll('button').find((b) => b.text().includes('version.deployDocker'))
    expect(dockerTab).toBeDefined()
    await dockerTab!.trigger('click')
    expect(wrapper.text()).toContain('ghcr.io/cc-kris/cc2api:0.3.27')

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

  it('shows rollback entry even when hasUpdate is true', async () => {
    appState.hasUpdate = true
    appState.latestVersion = '0.3.29'
    listRollbackVersions.mockResolvedValue({
      versions: [
        { version: '0.3.27', published_at: '2026-07-08T00:00:00Z', html_url: 'https://example.com/27' }
      ]
    })

    const wrapper = mount(VersionBadge, {
      global: { stubs: { Icon: true, transition: false } }
    })

    await wrapper.get('button').trigger('click')
    expect(wrapper.find('[data-test="rollback-toggle"]').exists()).toBe(true)
    await wrapper.get('[data-test="rollback-toggle"]').trigger('click')
    await flushPromises()

    expect(listRollbackVersions).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-test="rollback-version-0.3.27"]').exists()).toBe(true)
  })

  it('shows restart error and avoids countdown on explicit HTTP 4xx/5xx restart error', async () => {
    listRollbackVersions.mockResolvedValue({
      versions: [
        { version: '0.3.27', published_at: '2026-07-08T00:00:00Z', html_url: 'https://example.com/27' }
      ]
    })
    rollback.mockResolvedValue({ message: 'ok', need_restart: true })
    restartService.mockRejectedValueOnce({ status: 500, message: 'restart denied' })

    const wrapper = mount(VersionBadge, {
      global: { stubs: { Icon: true, transition: false } }
    })

    await wrapper.get('button').trigger('click')
    await wrapper.get('[data-test="rollback-toggle"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="rollback-version-0.3.27"]').trigger('click')
    await wrapper.get('[data-test="rollback-submit"]').trigger('click')
    await wrapper.get('[data-test="rollback-submit"]').trigger('click')
    await flushPromises()

    const restartBtn = wrapper.findAll('button').find((b) => b.text().includes('version.restartNow'))
    expect(restartBtn).toBeDefined()
    await restartBtn!.trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="restart-error"]').text()).toContain('restart denied')
    expect(wrapper.text()).not.toContain('version.restarting')
  })
})
