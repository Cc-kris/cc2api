import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import GroupsView from '../GroupsView.vue'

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

const grokGroup = {
  id: 7, name: 'Grok search fixture', description: '', platform: 'grok', rate_multiplier: 1, is_exclusive: false,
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

describe('GroupsView search pricing', () => {
  beforeEach(() => {
    update.mockReset().mockResolvedValue({})
    create.mockReset().mockResolvedValue({})
  })

  it.each(['999999999999.12345678', '0', ''])('saves %j and reloads the exact API value', async (raw) => {
    const stored = { ...grokGroup, search_price_per_1k: '12.12345678' as string | null }
    update.mockImplementation(async (_id, updates) => {
      Object.assign(stored, JSON.parse(JSON.stringify(updates)))
      return stored
    })
    const wrapper = await mountView()
    const edit = () => (wrapper.vm as any).handleEdit(stored)
    await edit()
    const field = wrapper.get<HTMLInputElement>('#edit-group-search-price')
    expect(field.element.value).toBe('12.12345678')
    await field.setValue(raw)
    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()
    expect(update.mock.calls[0][1]).toHaveProperty('search_price_per_1k', raw || null)
    await edit()
    expect(wrapper.get<HTMLInputElement>('#edit-group-search-price').element.value).toBe(raw)
    wrapper.unmount()
  })

  it('omits unchanged or hidden values when editing', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    await vm.handleEdit({ ...grokGroup, search_price_per_1k: '0' })
    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()
    expect(update.mock.calls[0][1]).not.toHaveProperty('search_price_per_1k')
    await vm.handleEdit({ ...grokGroup, platform: 'openai', search_price_per_1k: '0' })
    expect(wrapper.find('#edit-group-search-price').exists()).toBe(false)
    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()
    expect(update.mock.calls[1][1]).not.toHaveProperty('search_price_per_1k')
    wrapper.unmount()
  })

  it('blocks negative create prices and clears the localized error when corrected', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.createForm.name = 'New Grok group'
    vm.createForm.platform = 'grok'
    vm.showCreateModal = true
    await flushPromises()
    const field = wrapper.get('#create-group-search-price')
    expect(field.attributes('aria-invalid')).toBe('false')
    await field.setValue('-1')
    expect(field.attributes('aria-invalid')).toBe('false')
    await wrapper.get('#create-group-form').trigger('submit')
    expect(create).not.toHaveBeenCalled()
    expect(field.attributes('aria-describedby')).toContain('create-group-search-price-error')
    expect(wrapper.get('#create-group-search-price-error').text()).toContain('searchPricing.invalid')
    await field.setValue('0,012345678')
    expect(field.attributes('aria-invalid')).toBe('true')
    await field.setValue('12,12345678')
    expect(field.attributes('aria-invalid')).toBe('false')
    await wrapper.get('#create-group-form').trigger('submit')
    await flushPromises()
    expect(create.mock.calls[0][0]).toHaveProperty('search_price_per_1k', '12.12345678')
    wrapper.unmount()
  })
})
