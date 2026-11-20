import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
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
const grokGroup = {
  id: 7, name: 'Grok search fixture', description: '', platform: 'grok', rate_multiplier: 1, is_exclusive: false,
  status: 'active', subscription_type: 'standard', allow_image_generation: true, image_count_billing: true,
  image_rate_independent: false, image_rate_multiplier: 1, supported_model_scopes: [], model_routing: {},
}

const mountView = async (locale: 'en' | 'zh') => {
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })],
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

const tierSelector = (mode: string, family: string, tier: string) =>
  `#${mode}-group-form [data-model-family="${family}"][data-resolution="${tier}"]`
const base = 'grok-imagine-video'
const v15 = 'grok-imagine-video-1.5'
const future = 'grok-imagine-video-future'

describe.each(['en', 'zh'] as const)('GroupsView video model pricing (%s)', (locale) => {
  beforeEach(() => {
    update.mockReset().mockResolvedValue({})
    create.mockReset().mockResolvedValue({})
  })

  it('creates sparse overrides and preserves a free tier', async () => {
    const wrapper = await mountView(locale)
    const vm = wrapper.vm as any
    vm.showCreateModal = true
    vm.createForm.platform = 'grok'
    vm.createForm.name = 'New video group'
    await flushPromises()
    expect(wrapper.get('#create-group-video-model-prices-hint').text()).toContain(locale === 'en' ? 'USD per second' : '美元／秒')
    await wrapper.get(tierSelector('create', base, '480p')).setValue('0')
    await wrapper.get(tierSelector('create', v15, '720p')).setValue('0.12345')
    await wrapper.get('#create-group-form').trigger('submit')
    await flushPromises()
    expect(create.mock.calls[0][0].video_model_prices).toEqual({ [base]: { '480p': 0 }, [v15]: { '720p': 0.12345 } })
    wrapper.unmount()
  })

  it('preserves future models, omits untouched values, and clears with an empty map', async () => {
    const wrapper = await mountView(locale)
    const vm = wrapper.vm as any
    const stored = { ...grokGroup, video_model_prices: { [v15]: { '720p': 0 }, [future]: { '1080p': 0.25 } } }
    const edit = () => vm.handleEdit(stored)
    const submit = async () => { await wrapper.get('#edit-group-form').trigger('submit'); await flushPromises() }
    await edit()
    expect(wrapper.get<HTMLInputElement>(tierSelector('edit', future, '1080p')).element.value).toBe('0.25')
    expect(wrapper.get<HTMLInputElement>(tierSelector('edit', v15, '720p')).element.value).toBe('0')
    await submit()
    expect(update.mock.calls[0][1]).not.toHaveProperty('video_model_prices')
    await edit()
    await wrapper.get(tierSelector('edit', base, '480p')).setValue('0.1')
    await submit()
    expect(update.mock.calls[1][1].video_model_prices).toEqual({ ...stored.video_model_prices, [base]: { '480p': 0.1 } })
    await edit()
    await wrapper.get(tierSelector('edit', v15, '720p')).setValue('')
    await wrapper.get(tierSelector('edit', future, '1080p')).setValue('')
    await submit()
    expect(update.mock.calls[2][1]).toHaveProperty('video_model_prices', {})
    wrapper.unmount()
  })

  it('rejects a negative tier with localized inline feedback', async () => {
    const wrapper = await mountView(locale)
    await (wrapper.vm as any).handleEdit(grokGroup)
    const field = wrapper.get(tierSelector('edit', v15, '720p'))
    await field.setValue('-0.1')
    await wrapper.get('#edit-group-form').trigger('submit')
    expect(update).not.toHaveBeenCalled()
    expect(field.attributes('aria-invalid')).toBe('true')
    expect(wrapper.get(`#${field.attributes('id')}-error`).text()).toContain(locale === 'en' ? 'non-negative' : '非负')
    wrapper.unmount()
  })
})
