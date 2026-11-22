import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

const apiMocks = vi.hoisted(() => ({
  list: vi.fn(),
  getAll: vi.fn(),
  getUsageSummary: vi.fn(),
  getCapacitySummary: vi.fn(),
  getModelsListCandidates: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  delete: vi.fn(),
  updateSortOrder: vi.fn(),
  accountsList: vi.fn(),
  accountsGetById: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: apiMocks.list,
      getAll: apiMocks.getAll,
      getUsageSummary: apiMocks.getUsageSummary,
      getCapacitySummary: apiMocks.getCapacitySummary,
      getModelsListCandidates: apiMocks.getModelsListCandidates,
      create: apiMocks.create,
      update: apiMocks.update,
      delete: apiMocks.delete,
      updateSortOrder: apiMocks.updateSortOrder,
    },
    accounts: {
      list: apiMocks.accountsList,
      getById: apiMocks.accountsGetById,
    },
  },
}))

import GroupsView from '../GroupsView.vue'
import i18n, { loadLocaleMessages } from '@/i18n'

interface Deferred<T> {
  promise: Promise<T>
  resolve: (value: T) => void
}

const deferred = <T,>(): Deferred<T> => {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((r) => {
    resolve = r
  })
  return { promise, resolve }
}

const savedGroup = (overrides: Record<string, unknown> = {}) => ({
  id: 7,
  name: 'Team A',
  description: '',
  platform: 'openai',
  rate_multiplier: 1,
  is_exclusive: false,
  status: 'active',
  subscription_type: 'standard',
  daily_limit_usd: null,
  weekly_limit_usd: null,
  monthly_limit_usd: null,
  image_price_1k: null,
  image_price_2k: null,
  image_price_4k: null,
  sort_order: 0,
  supported_model_scopes: ['openai'],
  models_list_config: { enabled: false, models: ['gpt-b', 'gpt-a'] },
  model_routing: null,
  model_pricing: {},
  fallback_group_id: null,
  fallback_group_id_on_invalid_request: null,
  copy_accounts_from_group_ids: [],
  ...overrides,
})

const mountView = () =>
  mount(GroupsView, {
    global: {
      plugins: [createPinia(), i18n],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="actions" /><slot name="filters" /><slot name="table" /><slot name="pagination" /><slot /></div>' },
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        DataTable: true,
        Pagination: true,
        ConfirmDialog: true,
        Select: true,
        EmptyState: true,
        PlatformIcon: true,
        Icon: true,
        GroupCapacityBadge: true,
        GroupVideoModelPrices: true,
        GroupRateMultipliersModal: true,
        GroupRPMOverridesModal: true,
        VueDraggable: { template: '<div><slot /></div>' },
      },
    },
  })

type VM = any

let consoleError: ReturnType<typeof vi.spyOn>

const expectNoModelsListErrors = () => {
  const modelsListErrors = consoleError.mock.calls.filter((call: unknown[]) =>
    String(call[0]).includes('Error loading group models list candidates'),
  )
  expect(modelsListErrors).toEqual([])
}

describe('GroupsView models list lifecycle', () => {
  beforeAll(async () => {
    await loadLocaleMessages('en')
    i18n.global.locale.value = 'en'
  })

  afterEach(() => {
    expectNoModelsListErrors()
    consoleError.mockRestore()
  })

  beforeEach(() => {
    setActivePinia(createPinia())
    vi.clearAllMocks()
    i18n.global.locale.value = 'en'
    consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    apiMocks.list.mockResolvedValue({ items: [], total: 0, pages: 1 })
    apiMocks.getAll.mockResolvedValue([])
    apiMocks.getUsageSummary.mockResolvedValue([])
    apiMocks.getCapacitySummary.mockResolvedValue([])
    apiMocks.getModelsListCandidates.mockResolvedValue(['gpt-a', 'gpt-b', 'gpt-c'])
    apiMocks.update.mockResolvedValue({})
    apiMocks.create.mockResolvedValue({})
    apiMocks.accountsList.mockResolvedValue({ items: [], total: 0, pages: 1 })
  })

  it('does not fetch candidates on mount while no dialog is open', async () => {
    mountView()
    await flushPromises()

    expect(apiMocks.getModelsListCandidates).not.toHaveBeenCalled()
  })

  it('sends an exact OpenAI per-search price on create without sending a Grok price', async () => {
    const wrapper = mountView()
    const vm = wrapper.vm as VM
    vm.openCreateModal()
    vm.createForm.name = 'Search group'
    vm.createForm.platform = 'openai'
    await flushPromises()

    const input = wrapper.get('#create-group-web-search-price')
    expect(wrapper.get('label[for="create-group-web-search-price"]').text()).toContain('USD per search')
    expect(input.attributes('aria-describedby')).toBe('create-group-web-search-price-hint')
    await input.setValue('0.12345678')
    await vm.handleCreateGroup()

    expect(apiMocks.create).toHaveBeenCalledTimes(1)
    const [payload] = apiMocks.create.mock.calls[0]
    expect(payload.web_search_price_per_call).toBe('0.12345678')
    expect(payload).not.toHaveProperty('search_price_per_1k')
    wrapper.unmount()
  })

  it('shows the localized per-search unit and default only for OpenAI groups', async () => {
    await loadLocaleMessages('zh')
    i18n.global.locale.value = 'zh'
    const wrapper = mountView()
    const vm = wrapper.vm as VM
    await vm.handleEdit(savedGroup())
    await flushPromises()

    expect(wrapper.get('label[for="edit-group-web-search-price"]').text()).toContain('美元／次')
    expect(wrapper.get('#edit-group-web-search-price-hint').text()).toContain('每次 0.01 美元')
    expect(wrapper.find('#edit-group-search-price').exists()).toBe(false)

    await vm.handleEdit(savedGroup({ platform: 'grok' }))
    await flushPromises()
    expect(wrapper.get('label[for="edit-group-search-price"]').text()).toContain('美元／千次')
    expect(wrapper.find('#edit-group-web-search-price').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each([
    ['0.25', '0', '0'],
    ['0', '', null],
    ['0.25', '0.25', undefined],
  ])('edits an OpenAI per-search price from %s to %s', async (stored, value, sent) => {
    const wrapper = mountView()
    const vm = wrapper.vm as VM
    await vm.handleEdit(savedGroup({ web_search_price_per_call: stored }))
    await flushPromises()

    const input = wrapper.get<HTMLInputElement>('#edit-group-web-search-price')
    expect(input.element.value).toBe(stored)
    await input.setValue(value)
    await vm.handleUpdateGroup()

    expect(apiMocks.update).toHaveBeenCalledTimes(1)
    const [, payload] = apiMocks.update.mock.calls[0]
    if (sent === undefined) expect(payload).not.toHaveProperty('web_search_price_per_call')
    else expect(payload.web_search_price_per_call).toBe(sent)
    expect(payload).not.toHaveProperty('search_price_per_1k')
    wrapper.unmount()
  })

  it('name-only edit keeps a disabled saved list in saved order', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as VM

    await vm.handleEdit(savedGroup())
    await flushPromises()
    vm.editForm.name = 'Team A renamed'
    await vm.handleUpdateGroup()
    await flushPromises()

    expect(apiMocks.update).toHaveBeenCalledTimes(1)
    const [, payload] = apiMocks.update.mock.calls[0]
    expect(payload.models_list_config).toEqual({ enabled: false, models: ['gpt-b', 'gpt-a'] })
  })

  it('name-only edit with disabled list and no saved models stays empty', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as VM

    await vm.handleEdit(savedGroup({ models_list_config: { enabled: false, models: [] } }))
    await flushPromises()
    vm.editForm.name = 'Team A renamed'
    await vm.handleUpdateGroup()
    await flushPromises()

    const [, payload] = apiMocks.update.mock.calls[0]
    expect(payload.models_list_config).toEqual({ enabled: false, models: [] })
  })

  it('a candidate response that arrives after the create dialog closes does not restore state', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as VM
    const pending = deferred<string[]>()
    apiMocks.getModelsListCandidates.mockReturnValueOnce(pending.promise)

    vm.openCreateModal()
    vm.closeCreateModal()
    pending.resolve(['gpt-a', 'gpt-b'])
    await flushPromises()

    expect(vm.createModelsListState.items).toEqual([])
    expect(vm.createModelsListLoading).toBe(false)
  })

  it('a slower response from the previous platform cannot overwrite the current platform', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as VM
    const openaiReq = deferred<string[]>()
    const anthropicReq = deferred<string[]>()
    apiMocks.getModelsListCandidates
      .mockReturnValueOnce(openaiReq.promise)
      .mockReturnValueOnce(anthropicReq.promise)

    vm.createForm.platform = 'openai'
    await flushPromises()
    vm.openCreateModal()
    vm.createForm.platform = 'anthropic'
    await flushPromises()

    anthropicReq.resolve(['claude-a'])
    await flushPromises()
    openaiReq.resolve(['gpt-a'])
    await flushPromises()

    expect(vm.createModelsListState.items.map((item: { id: string }) => item.id)).toEqual(['claude-a'])
  })

  it('name-only edit keeps an enabled but empty saved list empty', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as VM

    await vm.handleEdit(savedGroup({ models_list_config: { enabled: true, models: [] } }))
    await flushPromises()
    vm.editForm.name = 'Team A renamed'
    await vm.handleUpdateGroup()
    await flushPromises()

    const [, payload] = apiMocks.update.mock.calls[0]
    expect(payload.models_list_config).toEqual({ enabled: true, models: [] })
  })

  it('disabling with zero selected models through the real controls saves [] and does not revive saved entries', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as VM

    await vm.handleEdit(savedGroup({ models_list_config: { enabled: true, models: ['gpt-b', 'gpt-a'] } }))
    await flushPromises()

    const toggle = wrapper.find('button[aria-label="Enable custom model list"]')
    expect(toggle.attributes('role')).toBe('switch')
    expect(toggle.attributes('aria-checked')).toBe('true')

    const boxA = wrapper.find('input[aria-label="Include gpt-a in model list"]')
    const boxB = wrapper.find('input[aria-label="Include gpt-b in model list"]')
    const boxC = wrapper.find('input[aria-label="Include gpt-c in model list"]')
    expect(boxA.exists() && boxB.exists() && boxC.exists()).toBe(true)
    await boxA.setValue(false)
    await boxB.setValue(false)
    await boxC.setValue(false)
    await toggle.trigger('click')
    await flushPromises()

    expect(toggle.attributes('aria-checked')).toBe('false')
    await vm.handleUpdateGroup()
    await flushPromises()

    const [, payload] = apiMocks.update.mock.calls[0]
    expect(payload.models_list_config).toEqual({ enabled: false, models: [] })
  })

  it('exposes accessible names for the switch, row checkboxes, and move buttons', async () => {
    const wrapper = mountView()
    await flushPromises()
    const vm = wrapper.vm as VM

    await vm.handleEdit(savedGroup({ models_list_config: { enabled: true, models: ['gpt-b', 'gpt-a'] } }))
    await flushPromises()

    expect(wrapper.find('button[aria-label="Enable custom model list"]').exists()).toBe(true)
    expect(wrapper.find('input[aria-label="Include gpt-b in model list"]').exists()).toBe(true)
    expect(wrapper.find('button[aria-label="Move gpt-b down"]').exists()).toBe(true)
    expect(wrapper.find('button[aria-label="Move gpt-a up"]').exists()).toBe(true)
  })
})
