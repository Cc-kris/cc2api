import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import GroupsView from '../GroupsView.vue'

const { api, showError, showSuccess } = vi.hoisted(() => ({
  api: {
    list: vi.fn(),
    create: vi.fn(),
    update: vi.fn(),
    getUsageSummary: vi.fn(),
    getCapacitySummary: vi.fn(),
    getModelsListCandidates: vi.fn(),
  },
  showError: vi.fn(),
  showSuccess: vi.fn(),
}))

const auth = reactive({ isSimpleMode: false, runModePending: false })
vi.mock('@/api/admin', () => ({ adminAPI: { groups: api } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess }) }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false, nextStep: vi.fn() }) }))

enableAutoUnmount(afterEach)

const baseGroup = {
  id: 21,
  name: 'TriState',
  description: '',
  platform: 'openai',
  status: 'active',
  sort_order: 0,
  created_at: '2026-12-13T00:00:00Z',
  updated_at: '2026-12-13T00:00:00Z',
  rate_multiplier: 1,
  is_exclusive: true,
  subscription_type: 'subscription',
  daily_limit_usd: 0,
  weekly_limit_usd: null,
  monthly_limit_usd: 50,
}

async function mountView(items = [baseGroup]) {
  api.list.mockResolvedValue({ items, total: items.length, pages: 1 })
  api.getUsageSummary.mockResolvedValue([
    { group_id: 21, today_cost: 0, yesterday_cost: 0, this_week_cost: 0, this_month_cost: 12.5, total_cost: 12.5 },
  ])
  api.getCapacitySummary.mockResolvedValue([])
  api.getModelsListCandidates.mockResolvedValue([])

  const wrapper = mount(GroupsView, {
    global: {
      plugins: [createPinia(), createI18n({ legacy: false, locale: 'en', missingWarn: false })],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="actions" /><slot name="filters" /><slot name="table" /></div>' },
        DataTable: {
          props: ['columns', 'data'],
          template: `<div>
            <div v-for="row in data" :key="row.id" :data-row="row.id">
              <div data-quota><slot name="cell-billing_type" :row="row" /></div>
              <div data-actions><slot name="cell-actions" :row="row" /></div>
            </div>
          </div>`,
        },
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show"><slot /><slot name="footer" /></div>',
        },
        Select: true,
        Icon: true,
        GroupRateMultipliersModal: true,
        GroupRPMOverridesModal: true,
        ModelAllowlistEditor: true,
        GroupI18nEditor: true,
        CodexModelsManifestEditor: true,
        VideoModelPriceFields: true,
        SearchPriceField: true,
        WebSearchPriceField: true,
        CompositeRoutesEditor: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

describe('GroupsView tri-state limits & error extraction (AC180 / AC181)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    Object.assign(auth, { isSimpleMode: false, runModePending: false })
    localStorage.removeItem('group-hidden-columns')
  })

  it('displays 0 as disabled instead of hiding it as unlimited, and omits null limits', async () => {
    const view = await mountView([baseGroup])
    const quotaText = view.get('[data-row="21"] [data-quota]').text()
    expect(quotaText).toContain('$0.00 / $0/admin.groups.limitDay')
    expect(quotaText).toContain('common.disabled')
    expect(quotaText).toContain('$12.50 / $50/admin.groups.limitMonth')
    expect(quotaText).not.toContain('admin.groups.limitWeek')
    expect(quotaText).not.toContain('admin.groups.subscription.noLimit')
  })

  it('shows noLimit only when all three limits are null', async () => {
    const view = await mountView([{
      ...baseGroup,
      daily_limit_usd: null,
      weekly_limit_usd: null,
      monthly_limit_usd: null,
    }])
    expect(view.get('[data-row="21"] [data-quota]').text()).toContain('admin.groups.subscription.noLimit')
  })

  it('submits 0 as number 0, empty as null, and positive as positive on create', async () => {
    api.create.mockResolvedValue({ ...baseGroup, id: 22 })
    const view = await mountView()
    const vm = view.vm as unknown as {
      showCreateModal: boolean
      createForm: {
        name: string
        subscription_type: string
        daily_limit_usd: number | string | null
        weekly_limit_usd: number | string | null
        monthly_limit_usd: number | string | null
      }
      handleCreateGroup: () => Promise<void>
    }

    vm.showCreateModal = true
    vm.createForm.name = 'New Sub'
    vm.createForm.subscription_type = 'subscription'
    vm.createForm.daily_limit_usd = 0
    vm.createForm.weekly_limit_usd = ''
    vm.createForm.monthly_limit_usd = 100
    await flushPromises()
    await vm.handleCreateGroup()
    await flushPromises()

    expect(api.create).toHaveBeenCalledTimes(1)
    const payload = api.create.mock.calls[0][0]
    expect(payload.daily_limit_usd).toBe(0)
    expect(payload.weekly_limit_usd).toBeNull()
    expect(payload.monthly_limit_usd).toBe(100)
  })

  it('preserves 0 and converts cleared or negative values to null on update', async () => {
    api.update.mockResolvedValue(baseGroup)
    const view = await mountView()
    const vm = view.vm as unknown as {
      handleEdit: (g: typeof baseGroup) => Promise<void>
      editForm: {
        daily_limit_usd: number | string | null
        weekly_limit_usd: number | string | null
        monthly_limit_usd: number | string | null
      }
      handleUpdateGroup: () => Promise<void>
    }

    await vm.handleEdit(baseGroup)
    await flushPromises()
    expect(vm.editForm.daily_limit_usd).toBe(0)
    expect(vm.editForm.weekly_limit_usd).toBeNull()
    expect(vm.editForm.monthly_limit_usd).toBe(50)

    vm.editForm.weekly_limit_usd = -5
    vm.editForm.monthly_limit_usd = ''
    await vm.handleUpdateGroup()
    await flushPromises()

    expect(api.update).toHaveBeenCalledTimes(1)
    const payload = api.update.mock.calls[0][1]
    expect(payload.daily_limit_usd).toBe(0)
    expect(payload.weekly_limit_usd).toBeNull()
    expect(payload.monthly_limit_usd).toBeNull()
  })

  it('uses extractApiErrorMessage on create/update failures and redacts credentials', async () => {
    api.create.mockRejectedValueOnce({ error: { message: 'Nested create error' } })
    const view = await mountView()
    const vm = view.vm as unknown as {
      createForm: { name: string }
      handleEdit: (g: typeof baseGroup) => Promise<void>
      handleCreateGroup: () => Promise<void>
      handleUpdateGroup: () => Promise<void>
    }

    vm.createForm.name = 'Fail Group'
    await vm.handleCreateGroup()
    expect(showError).toHaveBeenLastCalledWith('Nested create error')

    api.create.mockRejectedValueOnce({ message: 'upstream failed api_key=sk-secret-123456' })
    await vm.handleCreateGroup()
    expect(showError).toHaveBeenLastCalledWith('admin.groups.failedToCreate')

    await vm.handleEdit(baseGroup)
    api.update.mockRejectedValueOnce({ error: { detail: 'Bearer eyJhbGciOiJIUzI1NiJ9.secret' } })
    await vm.handleUpdateGroup()
    expect(showError).toHaveBeenLastCalledWith('admin.groups.failedToUpdate')
  })
})
