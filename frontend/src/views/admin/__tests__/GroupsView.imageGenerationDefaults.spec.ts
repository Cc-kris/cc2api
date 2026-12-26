import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import GroupsView from '../GroupsView.vue'

// 上游 47cb84b8b：新建 gemini / antigravity 分组默认开启生图，与后端 OR 语义一致。
const { create } = vi.hoisted(() => {
  vi.stubGlobal('localStorage', { getItem: vi.fn(() => null), setItem: vi.fn(), removeItem: vi.fn() })
  return { create: vi.fn() }
})

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: vi.fn().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 0 }),
      getAll: vi.fn().mockResolvedValue([]),
      getUsageSummary: vi.fn().mockResolvedValue([]),
      getCapacitySummary: vi.fn().mockResolvedValue([]),
      getModelsListCandidates: vi.fn().mockResolvedValue([]),
      update: vi.fn(),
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

describe('GroupsView create form image generation default', () => {
  beforeEach(() => {
    create.mockReset()
    create.mockResolvedValue({})
  })

  it.each(['gemini', 'antigravity', 'grok'])(
    'sends allow_image_generation=true for a new %s group even when the form field stayed false',
    async (platform) => {
      const wrapper = await mountView()
      const vm = wrapper.vm as any
      vm.showCreateModal = true
      vm.createForm.name = `${platform} 组`
      vm.createForm.platform = platform
      await flushPromises()
      expect(vm.createForm.allow_image_generation).toBe(false)

      await vm.handleCreateGroup()
      await flushPromises()

      expect(create.mock.calls[0][0]).toMatchObject({ allow_image_generation: true })
    },
  )

  it('keeps allow_image_generation=false for a new openai group', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.showCreateModal = true
    vm.createForm.name = 'openai 组'
    vm.createForm.platform = 'openai'
    await flushPromises()

    await vm.handleCreateGroup()
    await flushPromises()

    expect(create.mock.calls[0][0]).toMatchObject({ allow_image_generation: false })
  })

  it('shows the composite image generation switch, keeps its default off, and omits image count billing', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.showCreateModal = true
    vm.createForm.platform = 'composite'
    vm.createForm.name = 'Composite group'
    vm.createForm.max_reasoning_effort = 'high'
    vm.createForm.max_reasoning_effort_over_limit = 'deny'
    await flushPromises()

    const allowImages = wrapper.get<HTMLInputElement>('input[name="allow_image_generation"]')
    expect(allowImages.element.checked).toBe(false)
    expect(allowImages.element.disabled).toBe(false)
    expect(wrapper.find('[data-testid="create-image-count-billing"]').exists()).toBe(false)
    await vm.handleCreateGroup()
    expect(create).toHaveBeenCalledWith(expect.objectContaining({
      allow_image_generation: false,
      image_count_billing: false,
      max_reasoning_effort: '',
      max_reasoning_effort_over_limit: 'downgrade',
    }))
  })

  it('shows image count billing only for OpenAI with image generation enabled', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.showCreateModal = true
    vm.createForm.platform = 'openai'
    await flushPromises()
    await wrapper.get('input[name="allow_image_generation"]').setValue(true)
    expect(wrapper.find('[data-testid="create-image-count-billing"]').exists()).toBe(true)

    vm.createForm.platform = 'composite'
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('input[name="allow_image_generation"]').element.checked).toBe(true)
    expect(wrapper.find('[data-testid="create-image-count-billing"]').exists()).toBe(false)
  })
})
