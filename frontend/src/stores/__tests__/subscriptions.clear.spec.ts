import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'

const getActiveSubscriptions = vi.hoisted(() => vi.fn())

vi.mock('@/api/subscriptions', () => ({
  default: {
    getActiveSubscriptions,
  },
}))

import { useSubscriptionStore } from '../subscriptions'

function createDeferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((res, rej) => {
    resolve = res
    reject = rej
  })
  return { promise, resolve, reject }
}

describe('useSubscriptionStore.clear() (V10-T47 / R46)', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    getActiveSubscriptions.mockReset()
  })

  it('resets loading to false immediately and ignores stale pending responses after clear()', async () => {
    const first = createDeferred<any[]>()
    const second = createDeferred<any[]>()
    getActiveSubscriptions
      .mockReturnValueOnce(first.promise)
      .mockReturnValueOnce(second.promise)

    const store = useSubscriptionStore()

    const p1 = store.fetchActiveSubscriptions(true)
    expect(store.loading).toBe(true)

    store.clear()
    expect(store.loading).toBe(false)
    expect(store.activeSubscriptions).toEqual([])

    const p2 = store.fetchActiveSubscriptions(true)
    expect(store.loading).toBe(true)

    // Stale first request resolves after clear() — must not resurrect old data or flip loading off
    first.resolve([{ id: 1, group_id: 10 }])
    await p1
    expect(store.activeSubscriptions).toEqual([])
    expect(store.loading).toBe(true)

    second.resolve([{ id: 2, group_id: 20 }])
    await p2
    expect(store.activeSubscriptions).toEqual([{ id: 2, group_id: 20 }])
    expect(store.loading).toBe(false)
  })
})
