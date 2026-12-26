import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

import i18n, { loadLocaleMessages, setLocale } from '@/i18n'
import GroupsView from '../GroupsView.vue'

const { duplicate, showSuccess, showError } = vi.hoisted(() => ({
  duplicate: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: vi.fn().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 0 }),
      getAll: vi.fn().mockResolvedValue([]),
      getUsageSummary: vi.fn().mockResolvedValue([]),
      getCapacitySummary: vi.fn().mockResolvedValue([]),
      getModelsListCandidates: vi.fn().mockResolvedValue([]),
      duplicate,
    },
    accounts: { list: vi.fn().mockResolvedValue({ items: [], total: 0 }), getById: vi.fn() },
  },
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess, showInfo: vi.fn(), showWarning: vi.fn() }),
}))
vi.mock('@/stores/onboarding', () => ({
  useOnboardingStore: () => ({ isCurrentStep: () => false, nextStep: vi.fn() }),
}))

const sourceGroup = {
  id: 7, name: 'Source group', description: '', platform: 'openai', rate_multiplier: 1, is_exclusive: false,
  status: 'active', subscription_type: 'standard', allow_image_generation: false, image_count_billing: false,
  image_rate_independent: false, image_rate_multiplier: 1, supported_model_scopes: [], model_routing: {},
}

const mountView = async () => {
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot /></div>' },
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        DataTable: true, Pagination: true, ConfirmDialog: true, EmptyState: true, Select: true,
        PlatformIcon: true, Icon: true, GroupRateMultipliersModal: true, GroupRPMOverridesModal: true,
        GroupCapacityBadge: true, VueDraggable: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

describe('GroupsView duplicate', () => {
  beforeAll(async () => {
    setActivePinia(createPinia())
    await loadLocaleMessages('en')
    await setLocale('en')
  })

  beforeEach(() => {
    duplicate.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
  })

  it('duplicates the selected group and reports the new inactive copy name', async () => {
    duplicate.mockResolvedValue({ ...sourceGroup, id: 8, name: 'Source group copy', status: 'inactive' })
    const wrapper = await mountView()

    await (wrapper.vm as any).handleDuplicate(sourceGroup)
    await flushPromises()

    expect(duplicate).toHaveBeenCalledTimes(1)
    expect(duplicate).toHaveBeenCalledWith(7)
    expect(showSuccess).toHaveBeenCalledWith(
      'Group duplicated as "Source group copy" and disabled. Review its configuration before enabling it.',
    )
    expect(showError).not.toHaveBeenCalled()
  })

  it('shows the duplicate failure message when the request is rejected', async () => {
    duplicate.mockRejectedValue({ response: { status: 404, data: { code: 'GROUP_NOT_FOUND', message: 'not found' } } })
    const wrapper = await mountView()

    await (wrapper.vm as any).handleDuplicate(sourceGroup)
    await flushPromises()

    expect(showSuccess).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalledTimes(1)
  })

  it('ignores a second click while the same group is still duplicating', async () => {
    let resolve!: (value: unknown) => void
    duplicate.mockReturnValue(new Promise((r) => { resolve = r }))
    const wrapper = await mountView()
    const vm = wrapper.vm as any

    const first = vm.handleDuplicate(sourceGroup)
    await vm.handleDuplicate(sourceGroup)
    expect(duplicate).toHaveBeenCalledTimes(1)

    resolve({ ...sourceGroup, id: 8, status: 'inactive' })
    await first
    await flushPromises()
    expect(vm.duplicatingGroupIds.has(7)).toBe(false)
  })

  it('ignores stale async Codex manifest account name resolution from a previous group (AC160)', async () => {
    const { adminAPI } = await import('@/api/admin')
    let resolveStale!: (value: unknown) => void
    const getByIdMock = vi.mocked(adminAPI.accounts.getById)
    getByIdMock.mockReset()
    getByIdMock
      .mockReturnValueOnce(new Promise((r) => { resolveStale = r }) as never)
      .mockResolvedValueOnce({ id: 202, name: 'group-b-account' } as never)

    const wrapper = await mountView()
    const vm = wrapper.vm as any

    const groupA = {
      ...sourceGroup,
      id: 7,
      name: 'Group A',
      codex_models_manifest_config: { enabled: true, account_ids: [101], fallback_to_scheduler: false },
    }
    const groupB = {
      ...sourceGroup,
      id: 8,
      name: 'Group B',
      codex_models_manifest_config: { enabled: true, account_ids: [202], fallback_to_scheduler: false },
    }

    await vm.handleEdit(groupA)
    await vm.handleEdit(groupB)
    await flushPromises()

    expect(vm.editCodexManifestAccountNames).toEqual({ 202: 'group-b-account' })

    resolveStale({ id: 101, name: 'stale-group-a-account' })
    await flushPromises()

    expect(vm.editCodexManifestAccountNames).toEqual({ 202: 'group-b-account' })
    expect(vm.editCodexManifestAccountNames[101]).toBeUndefined()
  })

  it('ignores overlapping handleEdit(groupA) completion after handleEdit(groupB) wins (AC160)', async () => {
    const { adminAPI } = await import('@/api/admin')
    let resolveStaleRouting!: (value: unknown) => void
    const getByIdMock = vi.mocked(adminAPI.accounts.getById)
    getByIdMock.mockReset()
    getByIdMock.mockImplementation((id: number) => {
      if (id === 301) return new Promise((r) => { resolveStaleRouting = r }) as never
      if (id === 401) return Promise.resolve({ id: 401, name: 'group-b-routing-account' }) as never
      if (id === 202) return Promise.resolve({ id: 202, name: 'group-b-manifest-account' }) as never
      return Promise.resolve({ id, name: `acct-${id}` }) as never
    })

    const wrapper = await mountView()
    const vm = wrapper.vm as any

    const groupA = {
      ...sourceGroup,
      id: 7,
      name: 'Group A',
      model_routing: { 'gpt-a': [301] },
      codex_models_manifest_config: { enabled: true, account_ids: [101], fallback_to_scheduler: false },
    }
    const groupB = {
      ...sourceGroup,
      id: 8,
      name: 'Group B',
      model_routing: { 'gpt-b': [401] },
      codex_models_manifest_config: { enabled: true, account_ids: [202], fallback_to_scheduler: true },
    }

    const editA = vm.handleEdit(groupA)
    const editB = vm.handleEdit(groupB)
    await editB
    await flushPromises()

    expect(vm.editCodexManifestConfig).toEqual(groupB.codex_models_manifest_config)
    expect(vm.editModelRoutingRules).toHaveLength(1)
    expect(vm.editModelRoutingRules[0].pattern).toBe('gpt-b')
    expect(vm.editCodexManifestAccountNames).toEqual({ 202: 'group-b-manifest-account' })

    // Late completion of groupA's convertApiFormatToRoutingRules must not overwrite groupB.
    resolveStaleRouting({ id: 301, name: 'stale-group-a-routing-account' })
    await editA
    await flushPromises()

    expect(vm.editCodexManifestConfig).toEqual(groupB.codex_models_manifest_config)
    expect(vm.editModelRoutingRules).toHaveLength(1)
    expect(vm.editModelRoutingRules[0].pattern).toBe('gpt-b')
    expect(vm.editCodexManifestAccountNames).toEqual({ 202: 'group-b-manifest-account' })
  })
})
