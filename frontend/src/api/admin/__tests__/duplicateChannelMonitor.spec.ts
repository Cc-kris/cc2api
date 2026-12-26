import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/api/client', () => ({ default: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() }, apiClient: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() } }))

import { duplicate } from '@/api/admin/channelMonitor'

const keyOf = (callIndex: number): string => post.mock.calls[callIndex][2].headers['Idempotency-Key']

describe('duplicate channel monitor API', () => {
  beforeEach(() => {
    post.mockReset()
    globalThis.sessionStorage?.clear()
  })

  it('posts to the duplicate endpoint with an Idempotency-Key and returns the copy', async () => {
    const copy = { id: 8, name: 'prod (Copy)', enabled: false }
    post.mockResolvedValueOnce({ data: copy })

    const result = await duplicate(3)

    expect(post).toHaveBeenCalledWith('/admin/channel-monitors/3/duplicate', undefined, {
      headers: { 'Idempotency-Key': expect.stringMatching(/^channel-monitor-duplicate-3-/) }
    })
    expect(result).toEqual(copy)
  })

  it('reuses the key after an ambiguous failure and rotates it after a definitive 400', async () => {
    post.mockRejectedValueOnce({ status: 503 })
    post.mockResolvedValueOnce({ data: { id: 9 } })
    post.mockRejectedValueOnce({ status: 400, reason: 'INVALID_MONITOR_ID' })
    post.mockResolvedValueOnce({ data: { id: 10 } })

    await expect(duplicate(4)).rejects.toMatchObject({ status: 503 })
    await duplicate(4)
    expect(keyOf(1)).toBe(keyOf(0))

    await expect(duplicate(4)).rejects.toMatchObject({ status: 400 })
    await duplicate(4)
    expect(keyOf(3)).not.toBe(keyOf(2))
  })

  it('rotates the key after a 409 conflict, which is a definitive deleted-source/copy case', async () => {
    post.mockRejectedValueOnce({ status: 409, reason: 'CHANNEL_MONITOR_DUPLICATE_SOURCE_DELETED' })
    post.mockResolvedValueOnce({ data: { id: 1 } })

    await expect(duplicate(6)).rejects.toMatchObject({ status: 409 })
    await duplicate(6)
    // 409 是确定失败：key 已轮换，避免旧 key 反复撞同一冲突。
    expect(keyOf(1)).not.toBe(keyOf(0))
  })

  it('keeps the key after an in-progress 409 so the next retry replays instead of duplicating', async () => {
    post.mockRejectedValueOnce({ status: 409, reason: 'IDEMPOTENCY_IN_PROGRESS' })
    post.mockResolvedValueOnce({ data: { id: 12 } })

    await expect(duplicate(8)).rejects.toMatchObject({ status: 409 })
    await duplicate(8)
    expect(keyOf(1)).toBe(keyOf(0))
  })

  it('keeps the key in sessionStorage so a page reload can replay it', async () => {
    post.mockRejectedValueOnce({ status: 500 })
    await expect(duplicate(7)).rejects.toMatchObject({ status: 500 })

    // 模拟页面刷新：Map 清空，sessionStorage 仍在。
    vi.resetModules()
    const { duplicate: reloaded } = await import('@/api/admin/channelMonitor')
    post.mockResolvedValueOnce({ data: { id: 11 } })
    await reloaded(7)

    expect(keyOf(1)).toBe(keyOf(0))
  })
})