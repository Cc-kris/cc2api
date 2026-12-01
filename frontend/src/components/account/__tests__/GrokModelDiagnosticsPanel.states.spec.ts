import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account, GrokModelDiagnostics } from '@/types'
import * as accounts from '@/api/admin/accounts'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import Panel from '../GrokModelDiagnosticsPanel.vue'

vi.mock('@/api/admin/accounts', () => ({ getById: vi.fn(), syncUpstreamModels: vi.fn() }))
const getById = vi.mocked(accounts.getById)
const instant = Date.parse('2026-11-19T12:00:00Z')
const date = (offset: number) => new Date(instant + offset).toISOString()
const diagnostic = (overrides: Partial<GrokModelDiagnostics> = {}): GrokModelDiagnostics => ({
  state: 'fresh',
  source: 'upstream',
  endpoint: 'https://api.example.test/v1/models',
  models: ['grok-4.7'],
  mappings: [],
  fetched_at: date(-120_000),
  expires_at: date(3_600_000),
  ...overrides
})
const response = (raw: unknown) => ({ grok_model_diagnostics: raw }) as Account

const wrappers: ReturnType<typeof mount>[] = []
function render(locale: 'en' | 'zh') {
  const i18n = createI18n({ legacy: false, locale, messages: { en, zh } })
  const wrapper = mount(Panel, { attachTo: document.body, props: { accountId: 1 }, global: { plugins: [i18n] } })
  wrappers.push(wrapper)
  return wrapper
}

beforeEach(() => {
  vi.useFakeTimers({ toFake: ['Date', 'setTimeout', 'clearTimeout'] })
  vi.setSystemTime(instant)
  vi.resetAllMocks()
})
afterEach(() => {
  while (wrappers.length) wrappers.pop()?.unmount()
  vi.useRealTimers()
  vi.unstubAllGlobals()
})

// Each row is one catalog state with a model count, rendered in one locale.
// The label, the count wording, and the host come from the locale files, so the
// expected strings are pinned here for both languages.
describe('Grok model catalog state line', () => {
  it.each([
    {
      locale: 'en' as const,
      state: 'fresh' as const,
      models: ['grok-4.7'],
      expires: 3_600_000,
      line: 'Current · 1 model · api.example.test'
    },
    {
      locale: 'en' as const,
      state: 'stale' as const,
      models: ['grok-4.7'],
      expires: -1_000,
      line: 'Expired · 1 previously observed model · api.example.test'
    },
    {
      locale: 'en' as const,
      state: 'source_changed' as const,
      models: ['grok-4.7', 'grok-4.6'],
      expires: 3_600_000,
      line: 'Source changed · 2 previously observed models · api.example.test'
    },
    {
      locale: 'en' as const,
      state: 'unknown' as const,
      models: [],
      expires: 3_600_000,
      line: 'Not verified · No observed models · api.example.test'
    },
    {
      locale: 'zh' as const,
      state: 'fresh' as const,
      models: ['grok-4.7'],
      expires: 3_600_000,
      line: '当前有效 · 已观测 1 个模型 · api.example.test'
    },
    {
      locale: 'zh' as const,
      state: 'stale' as const,
      models: ['grok-4.7'],
      expires: -1_000,
      line: '已过期 · 历史观测 1 个模型 · api.example.test'
    },
    {
      locale: 'zh' as const,
      state: 'source_changed' as const,
      models: ['grok-4.7', 'grok-4.6'],
      expires: 3_600_000,
      line: '来源已变更 · 历史观测 2 个模型 · api.example.test'
    },
    {
      locale: 'zh' as const,
      state: 'unknown' as const,
      models: [],
      expires: 3_600_000,
      line: '未验证 · 已观测 0 个模型 · api.example.test'
    }
  ])('renders $locale $state with $models.length model(s) as "$line"', async ({ locale, state, models, expires, line }) => {
    getById.mockResolvedValueOnce(response(diagnostic({ state, models, expires_at: date(expires) })))
    const panel = render(locale)
    await flushPromises()
    // The line may also end with a localized "last observed" clause; the state, count, and host must appear in order.
    expect(panel.get('[data-testid=grok-catalog-state]').text().replace(/\s+/g, ' ').trim()).toContain(line)
    expect(panel.get('[data-testid=grok-catalog-state] span').text()).toBe('api.example.test')
    expect(getById).toHaveBeenCalledTimes(1)
  })
})
