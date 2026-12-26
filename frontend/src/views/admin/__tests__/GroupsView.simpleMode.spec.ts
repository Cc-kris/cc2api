import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { nextTick, reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import type { SimpleModeGroupResponse } from '@/types'
import GroupsView from '../GroupsView.vue'

const mocks = vi.hoisted(() => ({
  list: vi.fn(), create: vi.fn(), update: vi.fn(), delete: vi.fn(), duplicate: vi.fn(),
  getUsageSummary: vi.fn(), getCapacitySummary: vi.fn(), getModelsListCandidates: vi.fn(),
  showSuccess: vi.fn(), showError: vi.fn(),
}))
const auth = reactive({ isSimpleMode: true, runModePending: false })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => mocks }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))
vi.mock('@/api/admin', () => ({ adminAPI: { groups: mocks } }))

enableAutoUnmount(afterEach)
const group: SimpleModeGroupResponse = {
  id: 12, name: 'Team group', description: null, platform: 'openai', status: 'active',
  sort_order: 0, created_at: '2026-12-13T00:00:00Z', updated_at: '2026-12-13T00:00:00Z',
}
const composite = { ...group, id: 17, name: 'Composite group', platform: 'composite' } as const
const advanced = { rate_multiplier: 2, subscription_type: 'subscription' }
const page = (items: object[]) => ({ items, total: items.length, pages: 1 })

async function mountView() {
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [createPinia(), createI18n({ legacy: false, locale: 'en', missingWarn: false })],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /></div>' },
        DataTable: {
          props: ['columns', 'data'],
          template: `<div>
            <span v-for="column in columns" :key="column.key" :data-column="column.key" />
            <div v-for="row in data" :key="row.id" :data-row="row.id">
              <span>{{ row.name }}</span>
              <div data-counts><slot name="cell-account_count" :row="row" /></div>
              <slot name="cell-actions" :row="row" />
            </div>
          </div>`,
        },
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        ConfirmDialog: {
          props: ['show'], emits: ['confirm'],
          template: '<button v-if="show" data-testid="confirm-delete" @click="$emit(\'confirm\')" />',
        },
        Select: {
          props: ['modelValue', 'options', 'disabled'], emits: ['update:modelValue', 'change'],
          template: `<select :value="modelValue" :disabled="disabled" @change="$emit('update:modelValue', $event.target.value); $emit('change')">
            <option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option>
          </select>`,
        },
        Icon: true, GroupRateMultipliersModal: true, GroupRPMOverridesModal: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

describe('GroupsView in simple mode', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    Object.assign(auth, { isSimpleMode: true, runModePending: false })
    mocks.list.mockResolvedValue(page([group, composite]))
    mocks.create.mockResolvedValue(group)
    mocks.update.mockResolvedValue(group)
    mocks.getUsageSummary.mockResolvedValue([])
    mocks.getCapacitySummary.mockResolvedValue([])
    mocks.getModelsListCandidates.mockResolvedValue([])
  })

  it('shows basic data, defaults missing counts to zero and skips advanced requests and controls', async () => {
    const wrapper = await mountView()
    expect(wrapper.findAll('[data-column]').map(cell => cell.attributes('data-column')))
      .toEqual(['name', 'platform', 'account_count', 'status', 'actions'])
    expect(wrapper.get('[data-row="12"]').text()).toContain('Team group')
    expect(wrapper.get('[data-counts]').text().match(/0/g)).toHaveLength(3)
    expect(wrapper.find('[data-row="17"]').exists()).toBe(false)
    expect(wrapper.findAll('select')).toHaveLength(2)
    expect(wrapper.find('group-rate-multipliers-modal-stub').exists()).toBe(false)
    expect(wrapper.find('group-r-p-m-overrides-modal-stub').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('admin.groups.rateMultipliers')
    expect(wrapper.text()).not.toContain('admin.groups.rpmOverrides')
    expect(wrapper.find('[data-testid="group-duplicate"]').exists()).toBe(false)
    expect(mocks.getUsageSummary).not.toHaveBeenCalled()
    expect(mocks.getCapacitySummary).not.toHaveBeenCalled()
    expect(mocks.list.mock.lastCall?.[2].is_exclusive).toBeUndefined()
  })

  it('creates a group with exactly the basic fields and excludes composite', async () => {
    const wrapper = await mountView()
    await wrapper.get('[data-tour="groups-create-btn"]').trigger('click')
    const form = wrapper.get('#create-group-form')
    expect(form.findAll('input,textarea,select')).toHaveLength(3)
    expect(form.find('option[value="composite"]').exists()).toBe(false)
    await form.get('input').setValue('New team')
    await form.get('textarea').setValue('A basic group')
    await form.get('select').setValue('openai')
    await form.trigger('submit')
    await flushPromises()
    expect(mocks.create).toHaveBeenCalledTimes(1)
    expect(mocks.create).toHaveBeenCalledWith({ name: 'New team', description: 'A basic group', platform: 'openai' })
    expect(mocks.getModelsListCandidates).not.toHaveBeenCalled()
  })

  it('edits a reduced response using only writable basic fields', async () => {
    const wrapper = await mountView()
    const edit = wrapper.findAll('[data-row="12"] button').find(button => button.text() === 'common.edit')!
    await edit.trigger('click')
    const form = wrapper.get('#edit-group-form')
    expect(form.findAll('input,textarea,select')).toHaveLength(4)
    expect(form.get('[data-tour="group-form-platform"]').attributes('disabled')).toBeDefined()
    await form.get('input').setValue('Renamed')
    await form.get('select:not([disabled])').setValue('inactive')
    await form.trigger('submit')
    await flushPromises()
    expect(mocks.update).toHaveBeenCalledTimes(1)
    expect(mocks.update).toHaveBeenCalledWith(12, { name: 'Renamed', description: '', status: 'inactive' })
    expect(mocks.getModelsListCandidates).not.toHaveBeenCalled()
  })

  it('preserves the list row and displays the server message on 409', async () => {
    const error = { status: 409, reason: 'GROUP_NOT_EMPTY', message: 'Group still has accounts or keys' }
    mocks.delete.mockRejectedValueOnce(error)
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const wrapper = await mountView()
      const remove = wrapper.findAll('[data-row="12"] button').find(button => button.text() === 'common.delete')!
      await remove.trigger('click')
      await wrapper.get('[data-testid="confirm-delete"]').trigger('click')
      await flushPromises()
      expect(mocks.delete).toHaveBeenCalledTimes(1)
      expect(mocks.delete).toHaveBeenCalledWith(12)
      expect(mocks.list).toHaveBeenCalledTimes(1)
      expect(wrapper.get('[data-row="12"]').text()).toContain('Team group')
      expect(mocks.showError).toHaveBeenCalledWith(error.message)
      expect(mocks.showSuccess).not.toHaveBeenCalled()
    } finally {
      consoleError.mockRestore()
    }
  })

  it('restores the standard group and its controls after switching modes without writing groups', async () => {
    auth.isSimpleMode = false
    mocks.list.mockImplementation(async () => page(auth.isSimpleMode ? [group] : [{ ...group, ...advanced }, composite]))
    const wrapper = await mountView()
    expect(wrapper.find('[data-row="17"]').exists()).toBe(true)
    expect(wrapper.find('[data-column="usage"]').exists()).toBe(true)
    expect(mocks.getUsageSummary).toHaveBeenCalledTimes(1)
    expect(mocks.getCapacitySummary).toHaveBeenCalledTimes(1)
    auth.isSimpleMode = true
    await nextTick()
    await flushPromises()
    expect(wrapper.find('[data-row="17"]').exists()).toBe(false)
    expect(wrapper.find('[data-column="usage"]').exists()).toBe(false)
    expect(mocks.getUsageSummary).toHaveBeenCalledTimes(1)
    expect(mocks.getCapacitySummary).toHaveBeenCalledTimes(1)
    auth.isSimpleMode = false
    await nextTick()
    await flushPromises()
    expect(wrapper.find('[data-row="17"]').exists()).toBe(true)
    expect(wrapper.find('[data-column="rate_multiplier"]').exists()).toBe(true)
    expect(mocks.getUsageSummary).toHaveBeenCalledTimes(2)
    expect(mocks.update).not.toHaveBeenCalled()
    expect(mocks.delete).not.toHaveBeenCalled()
  })

  it('waits for the restored session mode before issuing advanced requests', async () => {
    Object.assign(auth, { isSimpleMode: false, runModePending: true })
    const wrapper = await mountView()
    expect(wrapper.find('[data-column="usage"]').exists()).toBe(false)
    expect(mocks.getUsageSummary).not.toHaveBeenCalled()
    Object.assign(auth, { isSimpleMode: true, runModePending: false })
    await nextTick()
    await flushPromises()
    expect(mocks.getUsageSummary).not.toHaveBeenCalled()
    expect(mocks.getCapacitySummary).not.toHaveBeenCalled()
  })
})
