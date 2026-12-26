import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'
import { reactive } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import GroupsView from '../GroupsView.vue'

const api = vi.hoisted(() => ({
  list: vi.fn(), getUsageSummary: vi.fn(), getCapacitySummary: vi.fn(),
}))
const auth = reactive({ isSimpleMode: false, runModePending: false })
vi.mock('@/api/admin', () => ({ adminAPI: { groups: api } }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ isCurrentStep: () => false }) }))

enableAutoUnmount(afterEach)
const storageKey = 'group-hidden-columns'
const groupName = `Team\n${'x'.repeat(120)}\nLast line`
const standardColumns = ['id', 'name', 'platform', 'billing_type', 'rate_multiplier', 'is_exclusive', 'account_count', 'capacity', 'usage', 'status', 'actions']
const reducedColumns = ['name', 'platform', 'account_count', 'status', 'actions']
const columnLabels: Record<string, string> = {
  id: 'admin.users.columns.id',
  name: 'admin.groups.columns.name',
  platform: 'admin.groups.columns.platform',
  billing_type: 'admin.groups.columns.billingType',
  rate_multiplier: 'admin.groups.columns.rateMultiplier',
  is_exclusive: 'admin.groups.columns.type',
  account_count: 'admin.groups.columns.accounts',
  capacity: 'admin.groups.columns.capacity',
  usage: 'admin.groups.columns.usage',
  status: 'admin.groups.columns.status',
}
const settingsButton = '[title="admin.users.columnSettings"]'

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
            <span v-for="col in columns" :key="col.key" :data-column="col.key">{{ col.label }}</span>
            <div v-for="row in data" :key="row.id">
              <template v-for="col in columns" :key="col.key">
                <div v-if="col.key === 'id' || col.key === 'name'" :data-cell="col.key">
                  <slot :name="'cell-' + col.key" :row="row" :value="row[col.key]">{{ row[col.key] }}</slot>
                </div>
              </template>
            </div>
          </div>`,
        },
        BaseDialog: true, Select: true, Icon: true,
        GroupRateMultipliersModal: true, GroupRPMOverridesModal: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

const displayedColumns = (view: Awaited<ReturnType<typeof mountView>>) =>
  view.findAll('[data-column]').map(cell => cell.attributes('data-column'))

beforeEach(() => {
  vi.resetAllMocks()
  localStorage.removeItem(storageKey)
  Object.assign(auth, { isSimpleMode: false, runModePending: false })
  api.list.mockResolvedValue({ items: [{ id: 12, name: groupName, platform: 'openai' }], total: 1, pages: 1 })
  api.getUsageSummary.mockResolvedValue([])
  api.getCapacitySummary.mockResolvedValue([])
})
afterEach(() => localStorage.removeItem(storageKey))

describe('GroupsView column preferences (V09 T36)', () => {
  it('hides only ID by default and wraps long names without losing their text', async () => {
    const view = await mountView()
    expect(displayedColumns(view)).toEqual(standardColumns.slice(1))
    expect(view.find('[data-cell="id"]').exists()).toBe(false)
    expect(localStorage.getItem(storageKey)).toBeNull()
    const name = view.get('[data-cell="name"] span')
    expect(name.element.textContent).toBe(groupName)
    expect(name.attributes('title')).toBe(groupName)
    expect(name.classes()).toEqual(expect.arrayContaining(['line-clamp-3', 'whitespace-pre-wrap', '[overflow-wrap:anywhere]']))
  })

  it('uses the rendered column keys for every column-settings menu item', async () => {
    const view = await mountView()
    await view.get(settingsButton).trigger('click')

    for (const key of standardColumns.filter(column => column !== 'actions')) {
      const item = view.findAll('button[aria-pressed]').find(button => button.text() === columnLabels[key])
      expect(item, `missing menu item for column ${key}`).toBeDefined()
      const wasVisible = displayedColumns(view).includes(key)
      await item!.trigger('click')
      expect(displayedColumns(view).includes(key)).toBe(!wasVisible)
      await item!.trigger('click')
      expect(displayedColumns(view).includes(key)).toBe(wasVisible)
    }
  })

  it('toggles the numeric ID, saves v2 preferences immediately, and restores them on remount', async () => {
    const view = await mountView()
    const settings = view.get(settingsButton)
    await settings.trigger('click')
    const id = view.get('button[aria-pressed="false"]')
    expect(id.text()).toBe('admin.users.columns.id')
    await id.trigger('click')
    expect(id.attributes('aria-pressed')).toBe('true')
    const usage = view.findAll('button[aria-pressed="true"]').find(button => button.text() === 'admin.groups.columns.usage')!
    await usage.trigger('click')
    expect(displayedColumns(view)).not.toContain('usage')
    expect(view.get('[data-cell="id"]').text()).toBe('12')
    expect(JSON.parse(localStorage.getItem(storageKey)!)).toEqual({
      v: 2, hidden: ['usage'], known: standardColumns.filter(key => key !== 'actions'),
    })
    await id.trigger('keydown', { key: 'Escape' })
    expect(settings.attributes('aria-expanded')).toBe('false')
    view.unmount()

    const restored = await mountView()
    expect(restored.get('[data-cell="id"]').text()).toBe('12')
    expect(displayedColumns(restored)).not.toContain('usage')
  })

  it.each([
    ['legacy array', ['usage']],
    ['v2 without known ID', { v: 2, hidden: ['usage'], known: ['name', 'usage'] }],
  ])('preserves the prior hidden column and defaults ID to hidden for %s', async (_label, preference) => {
    localStorage.setItem(storageKey, JSON.stringify(preference))
    const view = await mountView()
    expect(displayedColumns(view)).toEqual(standardColumns.filter(key => key !== 'id' && key !== 'usage'))
  })

  it.each([
    ['pending', { isSimpleMode: false, runModePending: true }],
    ['simple', { isSimpleMode: true, runModePending: false }],
  ])('does not apply or overwrite standard preferences in %s mode', async (_label, mode) => {
    const preference = JSON.stringify({ v: 2, hidden: ['usage', 'name'], known: standardColumns })
    localStorage.setItem(storageKey, preference)
    Object.assign(auth, mode)
    const view = await mountView()
    expect(displayedColumns(view)).toEqual(reducedColumns)
    expect(view.find(settingsButton).exists()).toBe(false)
    expect(api.getUsageSummary).not.toHaveBeenCalled()
    expect(localStorage.getItem(storageKey)).toBe(preference)

    Object.assign(auth, { isSimpleMode: false, runModePending: false })
    await flushPromises()
    expect(displayedColumns(view)).toEqual(standardColumns.filter(key => key !== 'usage' && key !== 'name'))
    expect(view.get('[data-cell="id"]').text()).toBe('12')
    expect(localStorage.getItem(storageKey)).toBe(preference)
  })
})
