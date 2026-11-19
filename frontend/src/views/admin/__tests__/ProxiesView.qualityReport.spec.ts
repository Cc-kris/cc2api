import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'

import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { Proxy, ProxyQualityCheckResult } from '@/types'
import ProxiesView from '../ProxiesView.vue'

const { list, checkProxyQuality } = vi.hoisted(() => ({
  list: vi.fn(),
  checkProxyQuality: vi.fn()
}))

vi.mock('@/api/admin', () => ({ adminAPI: { proxies: { list, checkProxyQuality } } }))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess: vi.fn(), showError: vi.fn() })
}))

const proxy: Proxy = {
  id: 1,
  name: 'Test proxy',
  protocol: 'http',
  host: 'proxy.example',
  port: 8080,
  username: null,
  status: 'active',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z'
}

const longTarget = 'Grok Regional Connectivity Verification'
const message = 'Authentication is required by the upstream provider.'
const report: ProxyQualityCheckResult = {
  proxy_id: proxy.id,
  score: 100,
  grade: 'A',
  summary: 'All checks passed',
  passed_count: 2,
  warn_count: 0,
  failed_count: 0,
  challenge_count: 0,
  checked_at: 1767225600,
  items: [
    { target: 'grok', status: 'pass', http_status: 401, latency_ms: 123, message },
    { target: longTarget, status: 'pass' }
  ]
}

const locales = [
  { locale: 'en', button: 'Quality Check', headers: ['Target', 'Status', 'HTTP', 'Latency', 'Message'], pass: 'Pass' },
  { locale: 'zh', button: '质量检测', headers: ['检测项', '状态', 'HTTP', '延迟', '说明'], pass: '通过' }
]

describe('proxy quality report table', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    list.mockResolvedValue({ items: [proxy], total: 1, page: 1, page_size: 20, pages: 1 })
    checkProxyQuality.mockResolvedValue(report)
  })

  it.each(locales)('keeps target and status columns readable in $locale', async ({ locale, button, headers, pass }) => {
    const wrapper = mount(ProxiesView, {
      global: {
        plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })],
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          TablePageLayout: { template: '<div><slot name="table" /></div>' },
          DataTable: {
            props: ['data'],
            template: '<div><slot v-for="row in data" :key="row.id" name="cell-actions" :row="row" /></div>'
          },
          BaseDialog: { props: ['show'], template: '<section v-if="show"><slot /></section>' },
          ConfirmDialog: true,
          ImportDataModal: true,
          Icon: true
        }
      }
    })

    try {
      await flushPromises()
      await wrapper.findAll('button').find((el) => el.text() === button)!.trigger('click')
      await flushPromises()
      expect(checkProxyQuality).toHaveBeenCalledWith(proxy.id)

      const table = wrapper.get('section table')
      expect(table.element.parentElement?.classList.contains('overflow-auto')).toBe(true)
      expect(table.get('thead').classes()).toContain('dark:bg-dark-800')
      const columns = table.findAll('thead th')
      expect(columns.map((column) => column.text())).toEqual(headers)
      for (const column of columns.slice(0, 4)) {
        expect(column.classes()).toContain('whitespace-nowrap')
      }

      const [grokRow, longRow] = table.findAll('tbody tr')
      const cells = grokRow.findAll('td')
      expect(cells.map((cell) => cell.text())).toEqual(['Grok', pass, '401', '123ms', message])
      expect(cells[1].get('.badge-success').classes()).toContain('whitespace-nowrap')
      expect(cells[4].classes()).not.toContain('whitespace-nowrap')
      const target = longRow.get('td:first-child')
      expect(target.text()).toBe(longTarget)
      expect(target.classes()).toEqual(expect.arrayContaining(['whitespace-nowrap', 'dark:text-white']))
    } finally {
      wrapper.unmount()
    }
  })
})
