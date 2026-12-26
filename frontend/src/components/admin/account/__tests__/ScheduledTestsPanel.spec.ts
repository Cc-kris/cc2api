import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import ScheduledTestsPanel from '../ScheduledTestsPanel.vue'
import type { ScheduledTestPlan, ScheduledTestResult } from '@/types'

const { listByAccount, listResults, deletePlan, showError } = vi.hoisted(() => ({
  listByAccount: vi.fn(),
  listResults: vi.fn(),
  deletePlan: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/api/admin', () => ({ adminAPI: { scheduledTests: {
  listByAccount, listResults, delete: deletePlan,
} } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))

enableAutoUnmount(afterEach)

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: Error) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

function plan(id: number): ScheduledTestPlan {
  return {
    id, account_id: 1, model_id: `model-${id}`, cron_expression: '*/30 * * * *',
    enabled: true, max_results: 100, auto_recover: false,
    last_run_at: null, next_run_at: null,
    created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z',
  }
}

function result(id: number, planId = 1): ScheduledTestResult {
  return {
    id, plan_id: planId, status: 'success', response_text: `response-${id}`,
    error_message: '', latency_ms: id,
    started_at: '2026-01-01T00:00:00Z', finished_at: '2026-01-01T00:00:01Z',
    created_at: '2026-01-01T00:00:00Z',
  }
}

type ResultsState = {
  results: ScheduledTestResult[]
  loadingResults: boolean
  expandedResultIds: Set<number>
}

async function panel() {
  const wrapper = shallowMount(ScheduledTestsPanel, {
    props: { show: false, accountId: 1, modelOptions: [] },
    global: { stubs: { BaseDialog: { template: '<div><slot /></div>' } } },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  const state = wrapper.vm as unknown as ResultsState
  const expand = (index: number) => wrapper.findAll('.flex.cursor-pointer.items-center')[index].trigger('click')
  return { wrapper, state, expand }
}

type Outcome = 'success' | 'failure'
function settle(request: ReturnType<typeof deferred<ScheduledTestResult[]>>, outcome: Outcome) {
  if (outcome === 'success') request.resolve([result(101)])
  else request.reject(new Error('stale failure'))
}

beforeEach(() => {
  vi.resetAllMocks()
  listByAccount.mockResolvedValue([plan(1), plan(2)])
  deletePlan.mockResolvedValue(undefined)
})

describe('ScheduledTestsPanel result request lifecycle (AC121)', () => {
  it('shows loading and then renders the active request results', async () => {
    const request = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(request.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    expect(listResults).toHaveBeenCalledWith(1, 20)
    expect(state.loadingResults).toBe(true)
    expect(wrapper.text()).toContain('common.loading')

    request.resolve([result(101)])
    await flushPromises()
    expect(state.loadingResults).toBe(false)
    expect(wrapper.text()).toContain('101ms')
    await wrapper.get('.cursor-pointer.text-xs').trigger('click')
    expect(wrapper.get('pre').text()).toBe('response-101')
    expect(showError).not.toHaveBeenCalled()
  })

  it('reports an active failure and clears loading', async () => {
    const request = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(request.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    request.reject(new Error('current failure'))
    await flushPromises()
    expect(showError).toHaveBeenCalledTimes(1)
    expect(showError).toHaveBeenCalledWith('current failure')
    expect(state.loadingResults).toBe(false)
    expect(state.results).toEqual([])
    expect(wrapper.text()).toContain('admin.scheduledTests.noResults')
  })

  it('clears previous results and expanded details immediately when switching plans', async () => {
    listResults.mockResolvedValueOnce([result(101)])
    const request = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(request.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    await flushPromises()
    await wrapper.get('.cursor-pointer.text-xs').trigger('click')
    expect(state.expandedResultIds.has(101)).toBe(true)

    await expand(1)
    expect(state.results).toEqual([])
    expect(state.expandedResultIds.size).toBe(0)
    expect(state.loadingResults).toBe(true)
    expect(wrapper.text()).not.toContain('101ms')
    request.resolve([])
    await flushPromises()
  })

  it.each<Outcome>(['success', 'failure'])('ignores stale %s and its loading cleanup while another plan is pending', async (outcome) => {
    const old = deferred<ScheduledTestResult[]>()
    const current = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(old.promise).mockReturnValueOnce(current.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    await expand(1)
    expect(listResults).toHaveBeenLastCalledWith(2, 20)

    settle(old, outcome)
    await flushPromises()
    expect(state.results).toEqual([])
    expect(state.loadingResults).toBe(true)
    expect(wrapper.text()).toContain('common.loading')
    expect(showError).not.toHaveBeenCalled()

    current.resolve([result(202, 2)])
    await flushPromises()
    expect(state.results).toEqual([result(202, 2)])
    expect(state.loadingResults).toBe(false)
    expect(wrapper.text()).toContain('202ms')
  })

  it.each<Outcome>(['success', 'failure'])('preserves newer results when stale %s settles last', async (outcome) => {
    const old = deferred<ScheduledTestResult[]>()
    const current = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(old.promise).mockReturnValueOnce(current.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    await expand(1)
    current.resolve([result(202, 2)])
    await flushPromises()

    settle(old, outcome)
    await flushPromises()
    expect(state.results).toEqual([result(202, 2)])
    expect(state.loadingResults).toBe(false)
    expect(wrapper.text()).toContain('202ms')
    expect(wrapper.text()).not.toContain('101ms')
    expect(showError).not.toHaveBeenCalled()
  })

  it.each<Outcome>(['success', 'failure'])('invalidates stale %s even after switching back to the same plan', async (outcome) => {
    const old = deferred<ScheduledTestResult[]>()
    const middle = deferred<ScheduledTestResult[]>()
    const current = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(old.promise).mockReturnValueOnce(middle.promise).mockReturnValueOnce(current.promise)
    const { state, expand } = await panel()
    await expand(0)
    await expand(1)
    await expand(0)

    settle(old, outcome)
    middle.resolve([result(202, 2)])
    await flushPromises()
    expect(state.results).toEqual([])
    expect(state.loadingResults).toBe(true)
    expect(showError).not.toHaveBeenCalled()
    current.resolve([result(303)])
    await flushPromises()
    expect(state.results).toEqual([result(303)])
    expect(state.loadingResults).toBe(false)
  })

  it.each<Outcome>(['success', 'failure'])('ignores late %s after collapsing a plan', async (outcome) => {
    const request = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(request.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    await expand(0)
    expect(state.loadingResults).toBe(false)
    settle(request, outcome)
    await flushPromises()
    expect(state.results).toEqual([])
    expect(state.loadingResults).toBe(false)
    expect(wrapper.text()).not.toContain('admin.scheduledTests.results')
    expect(showError).not.toHaveBeenCalled()
  })

  it.each<Outcome>(['success', 'failure'])('ignores late %s from a closed dialog after reopening', async (outcome) => {
    const old = deferred<ScheduledTestResult[]>()
    const current = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(old.promise).mockReturnValueOnce(current.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    await wrapper.setProps({ show: false })
    expect(state.results).toEqual([])
    expect(state.loadingResults).toBe(false)
    await wrapper.setProps({ show: true })
    await flushPromises()
    await expand(0)
    settle(old, outcome)
    await flushPromises()
    expect(state.results).toEqual([])
    expect(state.loadingResults).toBe(true)
    expect(showError).not.toHaveBeenCalled()
    current.resolve([result(303)])
    await flushPromises()
    expect(state.results).toEqual([result(303)])
    expect(state.loadingResults).toBe(false)
  })

  it('invalidates a pending request when the expanded plan is deleted', async () => {
    const request = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(request.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    await wrapper.findAll('button[title="admin.scheduledTests.deletePlan"]')[0].trigger('click')
    wrapper.findComponent({ name: 'ConfirmDialog' }).vm.$emit('confirm')
    await flushPromises()
    expect(deletePlan).toHaveBeenCalledWith(1)
    expect(state.loadingResults).toBe(false)
    request.resolve([result(101)])
    await flushPromises()
    expect(state.results).toEqual([])
    expect(showError).not.toHaveBeenCalled()
  })

  it.each<Outcome>(['success', 'failure'])('ignores late %s after disposal and resets loading', async (outcome) => {
    const request = deferred<ScheduledTestResult[]>()
    listResults.mockReturnValueOnce(request.promise)
    const { wrapper, state, expand } = await panel()
    await expand(0)
    wrapper.unmount()
    expect(state.loadingResults).toBe(false)
    settle(request, outcome)
    await flushPromises()
    expect(state.results).toEqual([])
    expect(state.loadingResults).toBe(false)
    expect(showError).not.toHaveBeenCalled()
  })

  it('clears settled results and expanded details on disposal', async () => {
    listResults.mockResolvedValueOnce([result(101)])
    const { wrapper, state, expand } = await panel()
    await expand(0)
    await flushPromises()
    await wrapper.get('.cursor-pointer.text-xs').trigger('click')
    wrapper.unmount()
    expect(state.results).toEqual([])
    expect(state.expandedResultIds.size).toBe(0)
    expect(state.loadingResults).toBe(false)
  })
})
