import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import GroupsView from '../GroupsView.vue'

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  delete: vi.fn(),
  duplicate: vi.fn(),
  getUsageSummary: vi.fn(),
  getCapacitySummary: vi.fn(),
  getModelsListCandidates: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))
const auth = reactive({ isSimpleMode: false, runModePending: false })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => mocks }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { groups: mocks } }))

enableAutoUnmount(afterEach)

const ordinaryGroup = {
  id: 11,
  name: 'OpenAI group',
  description: null,
  platform: 'openai',
  status: 'active',
  sort_order: 0,
  created_at: '2026-12-15T00:00:00Z',
  updated_at: '2026-12-15T00:00:00Z',
  rate_multiplier: 1,
  subscription_type: 'standard',
  account_count: 1,
  active_account_count: 1
}
const compositeGroup = {
  ...ordinaryGroup,
  id: 12,
  name: 'Composite group',
  platform: 'composite'
}
const anthropicGroup = { ...ordinaryGroup, id: 13, name: 'Anthropic group', platform: 'anthropic' }
const page = (items: object[]) => ({ items, total: items.length, pages: 1 })

async function mountView() {
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [createPinia(), createI18n({ legacy: false, locale: 'en', messages: { en }, missingWarn: false })],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
        DataTable: {
          props: ['columns', 'data'],
          template: `<div>
            <div v-for="row in data" :key="row.id" :data-row="row.id">
              <slot name="cell-actions" :row="row" />
            </div>
          </div>`
        },
        BaseDialog: {
          props: ['show', 'title'],
          template: '<div v-if="show" data-testid="dialog"><slot /><slot name="footer" /></div>'
        },
        ConfirmDialog: { props: ['show'], template: '<div v-if="show" />' },
        Select: {
          props: ['modelValue', 'options', 'disabled'],
          emits: ['update:modelValue', 'change'],
          template: `<select :value="modelValue" :disabled="disabled" @change="$emit('update:modelValue', $event.target.value); $emit('change')">
            <option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option>
          </select>`
        },
        CompositeRoutesEditor: {
          props: ['show', 'groupId', 'groupName'],
          template: '<div v-if="show" data-testid="composite-routes-editor-stub">{{ groupName }}</div>'
        },
        Icon: true,
        EmptyState: true,
        Pagination: true,
        GroupVideoModelPrices: true,
        GroupSearchPriceField: true,
        GroupI18nField: true,
        GroupModelAllowlistField: true,
        ReasoningEffortPolicyFields: true,
        GroupRateMultipliersModal: true,
        GroupRPMOverridesModal: true,
        CodexManifestAccountsField: true,
        GroupCapacityBadge: true,
        VueDraggable: true
      }
    }
  })
  await flushPromises()
  return wrapper
}

describe('GroupsView composite routes entry', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    Object.assign(auth, { isSimpleMode: false, runModePending: false })
    mocks.list.mockResolvedValue(page([ordinaryGroup, compositeGroup, anthropicGroup]))
    mocks.getUsageSummary.mockResolvedValue([])
    mocks.getCapacitySummary.mockResolvedValue([])
    mocks.getModelsListCandidates.mockResolvedValue([])
    mocks.create.mockResolvedValue(ordinaryGroup)
    mocks.update.mockResolvedValue(ordinaryGroup)
  })

  it('shows composite creation and route-management entry in standard mode', async () => {
    const wrapper = await mountView()
    expect(wrapper.find('[data-row="12"] [data-testid="composite-routes-action"]').exists()).toBe(true)
    const editButton = wrapper.findAll('[data-row="12"] button').find(button => button.text() === 'Edit')!
    await editButton.trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('#edit-group-form [data-tour="edit-group-form-name"]').element.value).toBe('Composite group')
    await wrapper.findAll('[data-testid="dialog"] button').find(button => button.text() === 'Cancel')!.trigger('click')

    await wrapper.get('[data-testid="composite-routes-action"]').trigger('click')
    expect(wrapper.get('[data-testid="composite-routes-editor-stub"]').text()).toContain('Composite group')

    await wrapper.get('[data-tour="groups-create-btn"]').trigger('click')
    expect(wrapper.get('#create-group-form option[value="composite"]').exists()).toBe(true)
  })

  it('allows cross-platform account sources only for composite groups', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.createForm.platform = 'composite'
    await flushPromises()
    expect(vm.copyAccountsGroupOptions.map((option: { value: number }) => option.value)).toEqual([11, 12, 13])
    vm.createForm.platform = 'openai'
    await flushPromises()
    expect(vm.copyAccountsGroupOptions.map((option: { value: number }) => option.value)).toEqual([11])

    await vm.handleEdit(compositeGroup)
    await flushPromises()
    expect(vm.copyAccountsGroupOptionsForEdit.map((option: { value: number }) => option.value)).toEqual([11, 13])
    await vm.handleEdit(ordinaryGroup)
    expect(vm.copyAccountsGroupOptionsForEdit).toEqual([])
  })

  it('sends safe reasoning defaults when updating a composite group with historical deny data', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    await vm.handleEdit({ ...compositeGroup, max_reasoning_effort: 'high', max_reasoning_effort_over_limit: 'deny' })
    await flushPromises()
    const allowImages = wrapper.get<HTMLInputElement>('#edit-group-form input[name="allow_image_generation"]')
    expect(allowImages.element.checked).toBe(false)
    await allowImages.setValue(true)
    expect(wrapper.find('[data-testid="edit-image-count-billing"]').exists()).toBe(false)
    await wrapper.get('#edit-group-form').trigger('submit')
    await flushPromises()

    expect(mocks.update).toHaveBeenCalledWith(12, expect.objectContaining({
      max_reasoning_effort: '',
      max_reasoning_effort_over_limit: 'downgrade',
      allow_image_generation: true,
      image_count_billing: false,
    }))
  })

  it('keeps composite creation, row, and route entry hidden in simple mode', async () => {
    Object.assign(auth, { isSimpleMode: true, runModePending: false })
    const wrapper = await mountView()

    expect(wrapper.find('[data-row="12"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="composite-routes-action"]').exists()).toBe(false)
    await wrapper.get('[data-tour="groups-create-btn"]').trigger('click')
    expect(wrapper.find('[data-tour="group-form-platform"] option[value="composite"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="composite-routes-editor-stub"]').exists()).toBe(false)
  })
})
