import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'

import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { Proxy } from '@/types'
import ProxiesView from '../ProxiesView.vue'
import Select from '@/components/common/Select.vue'

// V09-R23 / AC153 + AC224：代理列表的到期标签与「到期回退」字段。
const { list, getAll, getProxyAccounts, restoreAccounts } = vi.hoisted(() => ({
  list: vi.fn(),
  getAll: vi.fn(),
  getProxyAccounts: vi.fn(),
  restoreAccounts: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    proxies: {
      list,
      getAll,
      getProxyAccounts,
      restoreAccounts,
      create: vi.fn(),
      update: vi.fn(),
      checkProxyQuality: vi.fn()
    }
  }
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn(), showInfo: vi.fn() })
}))

const DAY = 24 * 60 * 60 * 1000
const NOW = new Date('2026-06-01T12:00:00Z').getTime()

const proxy = (overrides: Partial<Proxy> = {}): Proxy =>
  ({
    id: 1,
    name: 'Test proxy',
    protocol: 'http',
    host: 'proxy.example',
    port: 8080,
    username: null,
    password: null,
    status: 'active',
    expires_at: null,
    account_count: 0,
    fallback_mode: 'none',
    backup_proxy_id: null,
    expiry_warn_days: 7,
    created_at: '2026-01-01T00:00:00Z',
    updated_at: '2026-01-01T00:00:00Z',
    ...overrides
  }) as Proxy

// 只渲染到期列与操作列，其余列与本用例无关。
const DataTableStub = {
  props: ['data'],
  template: `<div>
    <div v-for="row in data" :key="row.id" class="expiry-row">
      <slot name="cell-expiry" :row="row" />
      <slot name="cell-account_count" :row="row" :value="row.account_count" />
    </div>
  </div>`
}

const mountView = async (locale: 'en' | 'zh') => {
  const i18n = createI18n({ legacy: false, locale, messages: { en, zh } })
  const wrapper = mount(ProxiesView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /></div>' },
        DataTable: DataTableStub,
        BaseDialog: {
          props: ['show'],
          template: '<section v-if="show"><slot /><slot name="footer" /></section>'
        },
        ConfirmDialog: true,
        ImportDataModal: true,
        Icon: true
      }
    }
  })
  await flushPromises()
  return wrapper
}

const listed = (items: Proxy[]) => {
  list.mockResolvedValue({ items, total: items.length, page: 1, page_size: 20, pages: 1 })
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.useFakeTimers()
  vi.setSystemTime(NOW)
  getAll.mockResolvedValue([proxy()])
})

describe('ProxiesView expiry badge (AC224)', () => {
  it.each([
    ['0 ms past', new Date(NOW).toISOString(), 'Expired'],
    ['under one day left', new Date(NOW + 60 * 60 * 1000).toISOString(), 'Less than 1 day'],
    ['exactly one day left', new Date(NOW + DAY).toISOString(), '1 days left'],
    ['three days left', new Date(NOW + 3 * DAY).toISOString(), '3 days left']
  ])('renders the %s tier', async (_label, expiresAt, expected) => {
    listed([proxy({ expires_at: expiresAt })])
    const wrapper = await mountView('en')
    try {
      // 到期列是这个用例唯一关心的内容；文案能出现即证明 cell-expiry 已接入视图。
      expect(wrapper.text()).toContain(expected)
    } finally {
      wrapper.unmount()
    }
  })

  it('counts overdue whole days and says never for an unlimited proxy', async () => {
    listed([
      proxy({ id: 1, expires_at: new Date(NOW - 2 * DAY - 1000).toISOString() }),
      proxy({ id: 2, name: 'forever' })
    ])
    const wrapper = await mountView('en')
    try {
      const text = wrapper.text()
      expect(text).toContain('Expired 2 days ago')
      expect(text).toContain('Never')
    } finally {
      wrapper.unmount()
    }
  })
})

describe('ProxiesView expiry fallback wording (AC153)', () => {
  it.each([
    ['en', ['Expiry fallback', 'None (keep the current proxy)']],
    ['zh', ['到期回退', '不回退（账号保持当前代理）']]
  ] as const)('uses the expiry wording in %s and never the failure wording', async (locale, expected) => {
    listed([proxy()])
    const wrapper = await mountView(locale)
    try {
      // 「到期回退」字段只在弹窗里出现，列表页本身不带这几个键。
      expect(wrapper.text()).not.toContain('Failure fallback')
      expect(wrapper.text()).not.toContain('失败回退')

      // 打开创建弹窗后三个回退选项必须齐全（AC153「选项和值不变」）。
      const createButton = wrapper
        .findAll('button')
        .find((b) => ['Create Proxy', '添加代理'].includes(b.text().trim()))
      expect(createButton, 'the create-proxy button must exist').toBeTruthy()
      await createButton!.trigger('click')
      await flushPromises()
      const afterOpen = wrapper.text()
      for (const fragment of expected) expect(afterOpen).toContain(fragment)
      const phrases =
        locale === 'en'
          ? ['None (keep the current proxy)', 'Switch to backup proxy', 'Switch to direct connection']
          : ['不回退（账号保持当前代理）', '切换到备用代理', '切换为直连']
      // Select 把选项渲染进 Teleport 的下拉层，收起时看不到文案，因此检查传入的 options。
      const fallbackSelect = wrapper
        .findAllComponents(Select)
        .find((select) => {
          const values = (select.props('options') as { value: unknown }[] | undefined)?.map((o) => o.value)
          return values?.includes('proxy') && values?.includes('direct') && values?.includes('none')
        })
      expect(fallbackSelect, 'the fallback-mode select must exist').toBeTruthy()
      const labels = ((fallbackSelect!.props('options') as { label: string }[]) ?? []).map((o) => o.label)
      expect(labels).toEqual(phrases)
    } finally {
      wrapper.unmount()
    }
  })
})
// AC223：代理账号弹窗提供批量恢复，且只在本代理仍有可恢复账号时出现。
describe('ProxiesView restore accounts (AC223)', () => {
  it('offers restore for a proxy whose accounts dialog lists bindings', async () => {
    listed([proxy({ account_count: 1 })])
    getProxyAccounts.mockResolvedValue([{ id: 5, name: 'acct', platform: 'openai', type: 'apikey', notes: '' }])
    restoreAccounts.mockResolvedValue({ restored_ids: [5], skipped_ids: [] })
    const wrapper = await mountView('en')
    try {
      // 「N 个账号」按钮打开账号弹窗（cell-account_count）。
      const accountsButton = wrapper
        .findAll('button')
        .find((b) => /account/i.test(b.text()))
      expect(accountsButton, 'the accounts action must exist').toBeTruthy()
      await accountsButton!.trigger('click')
      await flushPromises()

      const restoreButton = wrapper
        .findAll('button')
        .find((b) => b.text().trim() === 'Restore accounts')
      expect(restoreButton, 'restore must be offered when accounts are listed').toBeTruthy()

      await restoreButton!.trigger('click')
      await flushPromises()
      expect(restoreAccounts).toHaveBeenCalledWith(1, [5])
    } finally {
      wrapper.unmount()
    }
  })
})
