import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { Account, GrokModelDiagnostics } from '@/types'
import type { SyncUpstreamModelsResult } from '@/api/admin/accounts'
import * as accounts from '@/api/admin/accounts'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import Panel from '../GrokModelDiagnosticsPanel.vue'

vi.mock('@/api/admin/accounts', () => ({ getById: vi.fn(), syncUpstreamModels: vi.fn() }))
const getById = vi.mocked(accounts.getById)
const sync = vi.mocked(accounts.syncUpstreamModels)
const instant = Date.parse('2026-11-19T12:00:00Z')
const date = (offset: number) => new Date(instant + offset).toISOString()
const diagnostic = (overrides: Partial<GrokModelDiagnostics> = {}): GrokModelDiagnostics => ({
  state: 'fresh',
  source: 'upstream',
  endpoint: 'https://api.example.test/v1/models',
  models: ['grok-4.7'],
  mappings: [{ requested: 'local-alias', upstream: 'grok-4.6', status: 'not_listed' }],
  fetched_at: date(-120_000),
  expires_at: date(3600_000),
  ...overrides
})
const response = (raw: unknown) => ({ grok_model_diagnostics: raw }) as Account
function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(yes => { resolve = yes })
  return { promise, resolve }
}

const wrappers: ReturnType<typeof mount>[] = []
function render(id = 1, locale = 'en') {
  const i18n = createI18n({ legacy: false, locale, messages: { en, zh } })
  const wrapper = mount(Panel, { attachTo: document.body, props: { accountId: id }, global: { plugins: [i18n] } })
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

describe('Grok model diagnostics', () => {
  it('summarizes a fresh observation and keeps native details open when syncing', async () => {
    getById.mockResolvedValueOnce(response(diagnostic()))
    const result = deferred<SyncUpstreamModelsResult>()
    sync.mockReturnValueOnce(result.promise)
    const panel = render()
    await flushPromises()
    expect(panel.get('[data-testid=grok-catalog-state]').text()).toContain('Current · 1 model')
    expect(panel.get('[data-testid=grok-catalog-state]').text()).toContain('api.example.test')
    expect(panel.get('[data-testid=grok-catalog-missing]').text()).toContain('1 saved mapping target')
    const details = panel.get('details')
    expect(details.element.firstElementChild?.tagName).toBe('SUMMARY')
    details.element.setAttribute('open', '')
    const button = panel.get('[data-testid=sync-grok-catalog]')
    ;(button.element as HTMLButtonElement).focus()
    await button.trigger('click')
    await button.trigger('click')
    expect(button.attributes('aria-disabled')).toBe('true')
    expect(document.activeElement).toBe(button.element)
    expect(sync).toHaveBeenCalledTimes(1)
    result.resolve({ models: ['grok-4.7-new'], grok_model_diagnostics: diagnostic({ models: ['grok-4.7-new'] }) })
    await flushPromises()
    expect(button.attributes('aria-disabled')).toBe('false')
    expect(document.activeElement).toBe(button.element)
    expect(panel.get('[data-testid=grok-catalog-announcement]').text()).toBe(en.admin.accounts.grokCatalog.synced)
    expect(panel.get('details').element.hasAttribute('open')).toBe(true)
    expect(panel.text()).toContain('grok-4.7-new')
  })

  it('ages fresh observations without a request and never reports stale differences as current', async () => {
    getById.mockResolvedValueOnce(response(diagnostic({ expires_at: date(5_000) })))
    const panel = render(1, 'zh')
    await flushPromises()
    expect(panel.text()).toContain('当前有效')
    vi.advanceTimersByTime(4_999)
    await flushPromises()
    expect(panel.text()).toContain('当前有效')
    vi.advanceTimersByTime(1)
    await flushPromises()
    expect(panel.text()).toContain('已过期')
    expect(panel.get('[data-testid=grok-catalog-state]').text()).toContain('历史观测 1 个模型')
    expect(panel.get('[data-testid=grok-catalog-announcement]').text()).toBe('')
    expect(panel.text()).toContain('历史观测模型')
    expect(panel.find('[data-testid=grok-catalog-missing]').exists()).toBe(false)
    expect(getById).toHaveBeenCalledTimes(1)
  })

  it('drops inherited values from both display and clipboard and never shows raw errors or URL secrets', async () => {
    const inheritedModels = ['grok-4.7', 'unused']
    delete inheritedModels[1]
    Object.setPrototypeOf(inheritedModels, Object.assign(Object.create(Array.prototype), { 1: 'inherited-model' }))
    const ownMapping = { requested: 'my-alias', status: 'listed' }
    Object.setPrototypeOf(ownMapping, { upstream: 'inherited-upstream' })
    const payload = Object.assign(Object.create({ source: 'upstream' }), diagnostic({
      endpoint: 'https://fake-user:url-secret@api.example.test/private-path?token=query-secret',
      models: inheritedModels,
      last_attempt: { status: 'failed', started_at: date(0), finished_at: date(0), error_code: 'body-secret' }
    }), { mappings: [Object.create({ requested: 'inherited-request' }), ownMapping] })
    delete payload.source
    getById.mockResolvedValueOnce(response(payload))
    const copy = vi.fn().mockResolvedValue(undefined)
    // Stub a facade instead of mutating jsdom's shared navigator object.
    vi.stubGlobal('navigator', { clipboard: { writeText: copy } })
    const panel = render()
    await flushPromises()
    expect(panel.text()).toContain('api.example.test')
    for (const hidden of ['inherited-model', 'inherited-upstream', 'inherited-request', 'url-secret', 'query-secret', 'body-secret', 'private-path']) {
      expect(panel.text()).not.toContain(hidden)
    }
    await panel.findAll('button').find(button => button.text() === 'Copy model IDs')?.trigger('click')
    expect(copy).toHaveBeenCalledWith('grok-4.7')
  })

  it('ignores a superseded account response and aborts when the edit dialog closes', async () => {
    const previous = deferred<Account>()
    const current = deferred<Account>()
    getById.mockReturnValueOnce(previous.promise).mockReturnValueOnce(current.promise)
    const panel = render()
    const oldSignal = getById.mock.calls[0][1]
    await panel.setProps({ accountId: 2 })
    expect(oldSignal?.aborted).toBe(true)
    previous.resolve(response(diagnostic({ models: ['old-account-model'] })))
    await flushPromises()
    expect(panel.text()).not.toContain('old-account-model')
    expect(panel.find('[data-testid=grok-catalog-loading]').exists()).toBe(true)
    const currentSignal = getById.mock.calls[1][1]
    wrappers.pop()
    panel.unmount()
    expect(currentSignal?.aborted).toBe(true)
    expect(vi.getTimerCount()).toBe(0)
    current.resolve(response(diagnostic()))
    await flushPromises()
  })

  it('rereads details on fallback without treating configured IDs as observed', async () => {
    getById.mockResolvedValueOnce(response(diagnostic()))
      .mockResolvedValueOnce(response(diagnostic({ state: 'source_changed', models: ['historical-model'] })))
    sync.mockResolvedValueOnce({ models: ['configured-only-model'], discovery_source: 'configured_fallback' })
    const panel = render()
    await flushPromises()
    await panel.get('[data-testid=sync-grok-catalog]').trigger('click')
    await flushPromises()
    expect(getById).toHaveBeenCalledTimes(2)
    expect(panel.text()).toContain('Configured IDs do not verify')
    expect(panel.text()).toContain('historical-model')
    expect(panel.text()).not.toContain('configured-only-model')
    expect(panel.find('[data-testid=grok-catalog-missing]').exists()).toBe(false)
  })

  it('updates a suspended tab immediately on focus and removes the scheduled clock on unmount', async () => {
    getById.mockResolvedValueOnce(response(diagnostic({ expires_at: date(5_000) })))
    const panel = render()
    await flushPromises()
    expect(vi.getTimerCount()).toBe(1)
    vi.setSystemTime(instant + 90_000)
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
    expect(panel.get('[data-testid=grok-catalog-state]').text()).toContain('Expired · 1 previously observed model')
    expect(getById).toHaveBeenCalledTimes(1)
    wrappers.pop()
    panel.unmount()
    document.dispatchEvent(new Event('visibilitychange'))
    expect(vi.getTimerCount()).toBe(0)
  })

  it('ignores a stale sync reread and an older clipboard completion', async () => {
    const reread = deferred<Account>()
    getById.mockResolvedValueOnce(response(diagnostic())).mockReturnValueOnce(reread.promise)
      .mockResolvedValueOnce(response(diagnostic({ models: ['new-account-model'] })))
    sync.mockResolvedValueOnce({ models: [], discovery_source: 'configured_fallback' })
    const earlierCopy = deferred<void>()
    const writeText = vi.fn().mockReturnValueOnce(earlierCopy.promise).mockRejectedValueOnce(new Error('clipboard denied'))
    vi.stubGlobal('navigator', { clipboard: { writeText } })
    const panel = render()
    await flushPromises()
    await panel.get('[data-testid=sync-grok-catalog]').trigger('click')
    await flushPromises()
    expect(getById).toHaveBeenCalledTimes(2)
    await panel.setProps({ accountId: 2 })
    await flushPromises()
    expect(getById.mock.calls[1][1]?.aborted).toBe(true)
    reread.resolve(response(diagnostic({ models: ['old-account-model'] })))
    await flushPromises()
    expect(panel.text()).not.toContain('old-account-model')
    expect(panel.text()).not.toContain('Configured IDs do not verify')
    const copy = panel.get('details button')
    await copy.trigger('click')
    await copy.trigger('click')
    await flushPromises()
    expect(writeText.mock.calls).toEqual([['new-account-model'], ['new-account-model']])
    expect(panel.text()).toContain('Could not copy.')
    earlierCopy.resolve(undefined)
    await flushPromises()
    expect(panel.text()).toContain('Could not copy.')
  })

  it('does not report confirmed differences if a configured-only sync reread fails', async () => {
    getById.mockResolvedValueOnce(response(diagnostic())).mockRejectedValueOnce(new Error('reread failed'))
    sync.mockResolvedValueOnce({ models: ['configured-only-model'], discovery_source: 'configured_fallback' })
    const panel = render()
    await flushPromises()
    await panel.get('[data-testid=sync-grok-catalog]').trigger('click')
    await flushPromises()
    expect(panel.get('[data-testid=grok-catalog-state]').text()).toContain('Not verified · 1 previously observed model')
    expect(panel.text()).not.toContain('configured-only-model')
    expect(panel.find('[data-testid=grok-catalog-missing]').exists()).toBe(false)
  })

  it('uses localized failure text, retries a read and preserves the last observation on a failed sync', async () => {
    getById.mockRejectedValueOnce(new Error('secret transport message')).mockResolvedValueOnce(response(diagnostic()))
    sync.mockRejectedValueOnce(new Error('secret sync error'))
    const panel = render()
    await flushPromises()
    expect(panel.text()).toContain('Could not load catalog diagnostics')
    expect(panel.text()).not.toContain('secret transport message')
    const retry = panel.get<HTMLButtonElement>('[data-testid=grok-catalog-error] button')
    retry.element.focus()
    await retry.trigger('click')
    await flushPromises()
    const button = panel.get('[data-testid=sync-grok-catalog]')
    expect(document.activeElement).toBe(button.element)
    await button.trigger('click')
    await flushPromises()
    expect(panel.text()).toContain('The previous observation is kept')
    expect(panel.text()).toContain('grok-4.7')
    expect(panel.text()).not.toContain('secret sync error')
  })

  it.each([
    ['impossible February day', { fetched_at: '2026-02-31T12:00:00Z', expires_at: date(3600_000) }, false],
    ['impossible April day', { fetched_at: '2026-04-31T12:00:00Z', expires_at: date(3600_000) }, false],
    ['24:00 hour overflow', { fetched_at: date(-120_000), expires_at: '2026-11-19T24:00:00Z' }, true],
    ['invalid timezone offset', { fetched_at: '2026-11-19T11:00:00+25:00', expires_at: date(3600_000) }, false],
  ])('rejects %s instead of rolling over invalid calendar timestamps', async (_label, overrides, expectLastObserved) => {
    getById.mockResolvedValueOnce(response(diagnostic({ ...overrides, last_attempt: { status: 'success', started_at: '2026-02-31T12:00:00Z', finished_at: '2026-02-31T12:00:00Z' } })))
    const panel = render()
    await flushPromises()
    const headline = panel.get('[data-testid=grok-catalog-state]').text()
    expect(headline).toContain('Not verified')
    if (expectLastObserved) expect(headline).toContain('Last observed')
    else expect(headline).not.toContain('Last observed')
    expect(panel.find('[data-testid=grok-catalog-missing]').exists()).toBe(false)
    expect(panel.text()).not.toContain('Last sync attempt')
  })
})
