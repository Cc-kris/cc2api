import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import AccountsView from '../AccountsView.vue'

const { list } = vi.hoisted(() => ({ list: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { list, getBatchTodayStats: async () => ({ stats: {} }) },
  groups: { getAll: async () => [] },
  proxies: { getAll: async () => [] }
} }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({}) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ token: 'fixture' }) }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key, locale: { value: 'en' } })
}))

const DataTableStub = defineComponent({
  props: { data: { type: Array, default: () => [] }, loading: Boolean },
  template: `<div data-test="table">
    <template v-if="!loading">
      <div v-for="row in data" :key="row.id" :data-account-name="row.name" />
    </template>
  </div>`
})

function mountView() {
  return shallowMount(AccountsView, { global: { stubs: {
    AppLayout: { template: '<main><slot /></main>' },
    TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /></div>' },
    DataTable: DataTableStub,
    AccountTableActions: {
      emits: ['refresh'],
      template: `<button data-test="manual-refresh" @click="$emit('refresh')">refresh</button>`
    }
  } } })
}

function page(name: string) {
  return { items: [{ id: 38, name, platform: 'openai', type: 'apikey' }], total: 1, page: 1, page_size: 20, pages: 1 }
}

function deferList() {
  let finish!: (value: ReturnType<typeof page>) => void
  list.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
  return finish
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  localStorage.clear()
  list.mockReset().mockResolvedValue(page('compact row'))
})

describe('AccountsView lite refresh', () => {
  it('keeps existing rows mounted but inert while a manual list refresh is pending', async () => {
    const wrapper = mountView()
    await flushPromises()
    const row = wrapper.get('[data-account-name="compact row"]').element
    const table = wrapper.getComponent(DataTableStub)
    const container = table.element.parentElement!
    const finish = deferList()
    await wrapper.get('[data-test="manual-refresh"]').trigger('click')
    await flushPromises()
    expect(table.props('loading')).toBe(false)
    expect(wrapper.get('[data-account-name="compact row"]').element).toBe(row)
    expect(container.getAttribute('aria-busy')).toBe('true')
    expect(container.getAttribute('inert')).toBe('true')
    finish(page('updated row'))
    await flushPromises()
    expect(wrapper.get('[data-account-name="updated row"]').element).toBe(row)
    expect(container.getAttribute('aria-busy')).toBe('false')
    expect(container.getAttribute('inert')).toBe('false')
  })

  it('still shows the initial loading state when no rows are available', async () => {
    const finish = deferList()
    const wrapper = mountView()
    await flushPromises()
    const table = wrapper.getComponent(DataTableStub)
    expect(table.props('loading')).toBe(true)
    expect(table.element.parentElement!.getAttribute('aria-busy')).toBe('true')
    expect(table.element.parentElement!.getAttribute('inert')).toBe('false')
    finish(page('first row'))
    await flushPromises()
    expect(table.props('loading')).toBe(false)
    expect(wrapper.find('[data-account-name="first row"]').exists()).toBe(true)
  })
})
