import { beforeEach, describe, expect, it, vi } from 'vitest'

const { getMock } = vi.hoisted(() => ({
  getMock: vi.fn()
}))

vi.mock('../../client', () => ({
  apiClient: {
    get: getMock
  }
}))

import { clearLiveCapabilityCache, getLiveCapability } from '../groups'

describe('admin groups getLiveCapability', () => {
  beforeEach(() => {
    getMock.mockReset()
    clearLiveCapabilityCache()
  })

  it('deduplicates concurrent in-flight requests and caches successful results', async () => {
    let resolveReq!: (value: unknown) => void
    getMock.mockReturnValueOnce(
      new Promise((resolve) => {
        resolveReq = resolve
      })
    )

    const p1 = getLiveCapability()
    const p2 = getLiveCapability()
    expect(getMock).toHaveBeenCalledTimes(1)
    expect(getMock).toHaveBeenCalledWith('/admin/groups/live-capability')

    resolveReq({ data: { supported: false, reason: 'macOS Apple Silicon required' } })
    const [r1, r2] = await Promise.all([p1, p2])
    expect(r1).toEqual({ supported: false, reason: 'macOS Apple Silicon required' })
    expect(r2).toEqual(r1)

    const r3 = await getLiveCapability()
    expect(r3).toEqual(r1)
    expect(getMock).toHaveBeenCalledTimes(1)
  })

  it('does not cache failed capability requests so retries can succeed', async () => {
    getMock.mockRejectedValueOnce(new Error('network error'))
    getMock.mockResolvedValueOnce({ data: { supported: true } })

    await expect(getLiveCapability()).rejects.toThrow('network error')
    await expect(getLiveCapability()).resolves.toEqual({ supported: true })
    expect(getMock).toHaveBeenCalledTimes(2)
  })

  it('rejects malformed responses missing a boolean supported field without caching them', async () => {
    getMock.mockResolvedValueOnce({ data: {} })
    getMock.mockResolvedValueOnce({ data: { supported: 'yes' } })
    getMock.mockResolvedValueOnce({ data: { supported: true } })

    await expect(getLiveCapability()).rejects.toThrow(/supported/i)
    await expect(getLiveCapability()).rejects.toThrow(/supported/i)
    await expect(getLiveCapability()).resolves.toEqual({ supported: true })
    expect(getMock).toHaveBeenCalledTimes(3)
  })

  it('prevents a stale in-flight response from overwriting a newer cache generation', async () => {
    let resolveStale!: (value: unknown) => void
    let resolveFresh!: (value: unknown) => void
    getMock
      .mockReturnValueOnce(new Promise((resolve) => { resolveStale = resolve }))
      .mockReturnValueOnce(new Promise((resolve) => { resolveFresh = resolve }))

    const stalePromise = getLiveCapability()
    const freshPromise = getLiveCapability({ force: true })

    resolveFresh({ data: { supported: true } })
    await expect(freshPromise).resolves.toEqual({ supported: true })

    resolveStale({ data: { supported: false, reason: 'stale' } })
    await stalePromise

    await expect(getLiveCapability()).resolves.toEqual({ supported: true })
    expect(getMock).toHaveBeenCalledTimes(2)
  })
})
