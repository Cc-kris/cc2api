import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import GroupsView from '../GroupsView.vue'

// V03-T15：「允许生图」关闭时表单里的按张计费同步置为 false，提交的请求也是 false。
const { update, create } = vi.hoisted(() => {
  vi.stubGlobal('localStorage', { getItem: vi.fn(() => null), setItem: vi.fn(), removeItem: vi.fn() })
  return { update: vi.fn(), create: vi.fn() }
})

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: vi.fn().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 0 }),
      getAll: vi.fn().mockResolvedValue([]),
      getUsageSummary: vi.fn().mockResolvedValue([]),
      getCapacitySummary: vi.fn().mockResolvedValue([]),
      getModelsListCandidates: vi.fn().mockResolvedValue([]),
      update,
      create,
    },
    accounts: { list: vi.fn().mockResolvedValue({ items: [], total: 0 }), getById: vi.fn() },
  },
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn(), showWarning: vi.fn() }),
}))
vi.mock('@/stores/onboarding', () => ({
  useOnboardingStore: () => ({ isCurrentStep: () => false, nextStep: vi.fn() }),
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key, locale: { value: 'zh' } }) }
})

const openaiGroup = {
  id: 7, name: '生图组', description: '', platform: 'openai', rate_multiplier: 1, is_exclusive: false,
  status: 'active', subscription_type: 'standard', allow_image_generation: true, image_count_billing: true,
  image_rate_independent: false, image_rate_multiplier: 1, supported_model_scopes: [], model_routing: {},
}

const mountView = async () => {
  const wrapper = mount(GroupsView, {
    global: {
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

const checkboxFor = (wrapper: Awaited<ReturnType<typeof mountView>>, formId: string, labelKey: string) => {
  const label = wrapper.find(`#${formId}`).findAll('label').find((l) => l.text().trim().startsWith(labelKey))
  expect(label, labelKey).toBeTruthy()
  return label!.find('input[type="checkbox"]')
}

describe('GroupsView image count billing', () => {
  beforeEach(() => {
    update.mockReset().mockResolvedValue({})
    create.mockReset().mockResolvedValue({})
  })

  it('sends image_count_billing false after image generation is turned off in the edit form', async () => {
    const wrapper = await mountView()
    await (wrapper.vm as any).handleEdit({ ...openaiGroup })
    await flushPromises()

    const billing = wrapper.find('#edit-image-count-billing-input')
    expect((billing.element as HTMLInputElement).checked).toBe(true)

    await checkboxFor(wrapper, 'edit-group-form', 'admin.groups.imagePricing.allowImageGeneration').setValue(false)
    expect((wrapper.vm as any).editForm.image_count_billing).toBe(false)

    // 重新允许生图，按张计费保持关闭，需要管理员重新勾选。
    await checkboxFor(wrapper, 'edit-group-form', 'admin.groups.imagePricing.allowImageGeneration').setValue(true)
    // 勾选框随 v-if 重新创建，需要重新查找。
    const billingAgain = wrapper.find('#edit-image-count-billing-input')
    expect((billingAgain.element as HTMLInputElement).checked).toBe(false)
    await checkboxFor(wrapper, 'edit-group-form', 'admin.groups.imagePricing.allowImageGeneration').setValue(false)

    await wrapper.find('#edit-group-form').trigger('submit.prevent')
    await flushPromises()

    expect(update).toHaveBeenCalledTimes(1)
    expect(update.mock.calls[0][0]).toBe(7)
    expect(update.mock.calls[0][1]).toMatchObject({ allow_image_generation: false, image_count_billing: false })
  })

  it('keeps image_count_billing true when image generation stays on', async () => {
    const wrapper = await mountView()
    await (wrapper.vm as any).handleEdit({ ...openaiGroup })
    await flushPromises()

    await wrapper.find('#edit-group-form').trigger('submit.prevent')
    await flushPromises()

    expect(update.mock.calls[0][1]).toMatchObject({ allow_image_generation: true, image_count_billing: true })
  })

  it('sends false for a stored inconsistent group (billing on, image generation off)', async () => {
    const wrapper = await mountView()
    await (wrapper.vm as any).handleEdit({ ...openaiGroup, allow_image_generation: false })
    await flushPromises()

    await wrapper.find('#edit-group-form').trigger('submit.prevent')
    await flushPromises()

    expect(update.mock.calls[0][1]).toMatchObject({ allow_image_generation: false, image_count_billing: false })
  })

  it('sends false from the create form after image generation is turned off', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.showCreateModal = true
    vm.createForm.name = '新组'
    vm.createForm.platform = 'openai'
    vm.createForm.allow_image_generation = true
    await flushPromises()
    vm.createForm.image_count_billing = true
    await flushPromises()

    vm.createForm.allow_image_generation = false
    await flushPromises()
    expect(vm.createForm.image_count_billing).toBe(false)

    await vm.handleCreateGroup()
    await flushPromises()
    expect(create.mock.calls[0][0]).toMatchObject({ allow_image_generation: false, image_count_billing: false })
  })

  // V06-AC09：生图开关不应出现在非生图平台（如 kimi）的分组编辑表单中。
  it('hides the image generation controls for a non-image platform in the edit form', async () => {
    const wrapper = await mountView()
    await (wrapper.vm as any).handleEdit({ ...openaiGroup, platform: 'kimi', allow_image_generation: false })
    await flushPromises()

    const form = wrapper.find('#edit-group-form')
    expect(form.exists()).toBe(true)
    const labels = form.findAll('label').map((l) => l.text().trim())
    expect(labels.some((text) => text.startsWith('admin.groups.imagePricing.allowImageGeneration'))).toBe(false)
    expect(wrapper.find('#edit-image-count-billing-input').exists()).toBe(false)
  })

  // V06-AC09：全量受支持分组平台矩阵——区分「图片生成/按张计费」与「账号 OAuth/隐私过滤」两组显式能力门禁。
  it.each([
    { platform: 'openai', hasImageControls: true, hasCountBilling: true, hasAccountFilter: true },
    { platform: 'antigravity', hasImageControls: true, hasCountBilling: false, hasAccountFilter: true },
    { platform: 'gemini', hasImageControls: true, hasCountBilling: false, hasAccountFilter: true },
    { platform: 'grok', hasImageControls: true, hasCountBilling: false, hasAccountFilter: false },
    { platform: 'anthropic', hasImageControls: false, hasCountBilling: false, hasAccountFilter: true },
    { platform: 'seedace', hasImageControls: false, hasCountBilling: false, hasAccountFilter: true },
    { platform: 'kimi', hasImageControls: false, hasCountBilling: false, hasAccountFilter: false },
    { platform: 'zhipu', hasImageControls: false, hasCountBilling: false, hasAccountFilter: false },
    { platform: 'deepseek', hasImageControls: false, hasCountBilling: false, hasAccountFilter: false },
  ])('enforces image pricing, count billing, and OAuth filter gates for $platform in create & edit forms', async ({
    platform,
    hasImageControls,
    hasCountBilling,
    hasAccountFilter,
  }) => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any

    // Create form
    vm.showCreateModal = true
    vm.createForm.platform = platform
    vm.createForm.allow_image_generation = true
    await flushPromises()

    const createForm = wrapper.find('#create-group-form')
    expect(createForm.exists()).toBe(true)
    const createLabels = createForm.findAll('label').map((l) => l.text().trim())
    expect(createLabels.some((text) => text.startsWith('admin.groups.imagePricing.allowImageGeneration'))).toBe(hasImageControls)
    expect(wrapper.find('#create-image-count-billing-input').exists()).toBe(hasCountBilling)
    expect(createForm.text().includes('admin.groups.accountFilter.title')).toBe(hasAccountFilter)
    vm.showCreateModal = false
    await flushPromises()

    // Edit form (also verify stale image_count_billing=true is normalized to false on non-openai platforms)
    await vm.handleEdit({ ...openaiGroup, platform, allow_image_generation: true, image_count_billing: true })
    await flushPromises()

    const editForm = wrapper.find('#edit-group-form')
    expect(editForm.exists()).toBe(true)
    const editLabels = editForm.findAll('label').map((l) => l.text().trim())
    expect(editLabels.some((text) => text.startsWith('admin.groups.imagePricing.allowImageGeneration'))).toBe(hasImageControls)
    expect(wrapper.find('#edit-image-count-billing-input').exists()).toBe(hasCountBilling)
    expect(editForm.text().includes('admin.groups.accountFilter.title')).toBe(hasAccountFilter)

    await editForm.trigger('submit.prevent')
    await flushPromises()
    expect(update).toHaveBeenCalledTimes(1)
    expect(update.mock.calls[0][1]).toMatchObject({ image_count_billing: hasCountBilling })
  })

  it('clears image_count_billing and OAuth/privacy filters when switching from openai to grok', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.showCreateModal = true
    vm.createForm.platform = 'openai'
    vm.createForm.allow_image_generation = true
    vm.createForm.image_count_billing = true
    vm.createForm.require_oauth_only = true
    vm.createForm.require_privacy_set = true
    await flushPromises()

    vm.createForm.platform = 'grok'
    await flushPromises()

    expect(vm.createForm.image_count_billing).toBe(false)
    expect(vm.createForm.require_oauth_only).toBe(false)
    expect(vm.createForm.require_privacy_set).toBe(false)
    expect(wrapper.find('#create-image-count-billing-input').exists()).toBe(false)
  })
})
