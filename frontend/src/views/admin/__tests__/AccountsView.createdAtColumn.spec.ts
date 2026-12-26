import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'

import AccountsView from '../AccountsView.vue'
import AccountTableFilters from '@/components/admin/account/AccountTableFilters.vue'
import { listPlatforms, resetPlatformCatalog, setPlatformCatalog } from '@/constants/platformCatalog'
import { CONCRETE_PLATFORM_OPTIONS } from '@/constants/platforms'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import { i18n } from '@/i18n'

const { list, listWithEtag, getGroups, getProxies } = vi.hoisted(() => ({
  list: vi.fn(),
  listWithEtag: vi.fn(),
  getGroups: vi.fn().mockResolvedValue([]),
  getProxies: vi.fn().mockResolvedValue([])
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list,
      listWithEtag,
      getById: vi.fn(),
      getAvailableModels: vi.fn().mockResolvedValue([]),
      getBatchUsage: async () => ({}),
      getBatchTodayStats: async () => ({ stats: {} })
    },
    proxies: { getAll: getProxies },
    groups: { getAll: getGroups },
    settings: { getWebSearchEmulationConfig: vi.fn().mockResolvedValue({}) }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn(), showWarning: vi.fn(), showInfo: vi.fn() })
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'fixture' })
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key })
}))

enableAutoUnmount(afterEach)

beforeEach(() => {
  localStorage.clear()
  resetPlatformCatalog()
  list.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
  listWithEtag.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0, notModified: false })
})

afterEach(() => resetPlatformCatalog())

const readSource = (path: string) => readFileSync(resolve(process.cwd(), path), 'utf8')

describe('account platform filter covers the catalog (V09-AC144)', () => {
  it('offers every concrete platform, not only the ones the current page happens to contain', async () => {
    setPlatformCatalog({
      platforms: [
        { id: 'brand-new-provider', display_name: 'Brand New', gateway: 'none', cn_provider: false, group_platform: false, quota_platform: false }
      ]
    })
    await flushPromises()

    const values = CONCRETE_PLATFORM_OPTIONS.map(option => option.value)
    expect(values).toEqual(listPlatforms().map(spec => spec.id))
    expect(values).toContain('brand-new-provider')

    const source = readSource('src/components/admin/account/AccountTableFilters.vue')
    expect(source).toContain('...CONCRETE_PLATFORM_OPTIONS')
    // The filter must not derive its options from the loaded accounts.
    expect(source).not.toContain('accounts.value')
  })

  it('renders the catalog options in the filter regardless of which accounts are loaded', async () => {
    const wrapper = mount(AccountTableFilters, {
      props: { searchQuery: '', filters: { platform: '' }, groups: [] },
      global: { stubs: { teleport: true } }
    })
    await flushPromises()

    const platformSelect = wrapper.findAll('button[aria-label="Select option"]')[0]
    await platformSelect.trigger('click')
    await flushPromises()

    const rendered = wrapper.findAll('[role="option"]').map(option => option.text())
    // The "all platforms" entry plus one option per catalog platform, even
    // though this mount loaded no accounts at all.
    expect(rendered).toHaveLength(listPlatforms().length + 1)
  })
})

describe('account created at column (V09-AC144)', () => {
  function mountView() {
    return mount(AccountsView, {
      global: {
        stubs: {
          AppLayout: { template: '<main><slot /></main>' },
          TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
          DataTable: { name: 'DataTable', props: ['columns'], template: '<div />' },
          CreateAccountModal: { template: '<div />' },
          EditAccountModal: { template: '<div />' }
        }
      }
    })
  }

  it('is toggleable and sortable, and both locales name the column', async () => {
    const wrapper = mountView()
    await flushPromises()

    const table = wrapper.findComponent({ name: 'DataTable' })
    const columns = table.props('columns') as Array<{ key: string; sortable: boolean }>
    const created = columns.find(column => column.key === 'created_at')
    expect(created).toBeTruthy()
    expect(created?.sortable).toBe(true)

    const tools = wrapper.findAll('button').find(button => button.text().includes('admin.accounts.moreActions'))
    expect(tools).toBeTruthy()
    await tools?.trigger('click')
    await flushPromises()

    const toggle = wrapper.findAll('button').find(button => button.text().includes('admin.accounts.columns.createdAt'))
    expect(toggle).toBeTruthy()

    await toggle?.trigger('click')
    const hidden = JSON.parse(localStorage.getItem('account-hidden-columns') ?? '[]') as string[]
    expect(hidden).toContain('created_at')

    const visible = (table.props('columns') as Array<{ key: string }>).map(column => column.key)
    expect(visible).not.toContain('created_at')

    await toggle?.trigger('click')
    const restored = (table.props('columns') as Array<{ key: string }>).map(column => column.key)
    expect(restored).toContain('created_at')

    expect(en.admin.accounts.columns.createdAt.trim().length).toBeGreaterThan(0)
    expect(zh.admin.accounts.columns.createdAt.trim().length).toBeGreaterThan(0)
    expect(en.admin.accounts.columns.createdAt).not.toBe(zh.admin.accounts.columns.createdAt)
  })

  it('sends created_at as the sort key', () => {
    const source = readSource('src/views/admin/AccountsView.vue')
    expect(source).toContain("'created_at'")
    expect(source).toMatch(/ACCOUNT_SORTABLE_KEYS[\s\S]*'created_at'/)
    expect(source).toContain("#cell-created_at")
  })

  it('renders the created_at cell as a localized relative time', async () => {
    const fiveDaysAgo = new Date(Date.now() - 5 * 24 * 60 * 60 * 1000).toISOString()
    // formatRelativeTime resolves through the real global i18n instance; the
    // unit-test environment never loads locale messages, so register en/zh
    // here to observe the actual localized output.
    i18n.global.setLocaleMessage('en', en)
    i18n.global.setLocaleMessage('zh', zh)
    list.mockResolvedValueOnce({
      items: [{ id: 1, name: 'acct', platform_type: 'openai', created_at: fiveDaysAgo }],
      total: 1,
      pages: 1
    } as never)

    const wrapper = mount(AccountsView, {
      global: {
        stubs: {
          AppLayout: { template: '<main><slot /></main>' },
          TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
          DataTable: {
            props: ['columns', 'data'],
            // Render the real cell slot against real row data, so the
            // relative-time formatting in AccountsView actually executes.
            template: `<div v-if="columns.some(column => column.key === 'created_at')">
              <div v-for="row in data" :key="row.id" data-created-at-slot>
                <slot name="cell-created_at" :row="row" :value="row.created_at" />
              </div>
            </div>`
          },
          CreateAccountModal: { template: '<div />' },
          EditAccountModal: { template: '<div />' }
        }
      }
    })
    await flushPromises()

    // The stub renders the created_at slot inside a dedicated container, so
    // the first span inside it is the relative-time output.
    const cellText = wrapper.find('[data-created-at-slot] span').text()
    const zhText = zh.common.time.daysAgo
    const enText = en.common.time.daysAgo
    expect([zhText.replace('{n}', '5'), enText.replace('{n}', '5')]).toContain(cellText)
  })
})
