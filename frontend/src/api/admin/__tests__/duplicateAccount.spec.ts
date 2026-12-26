import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/api/client', () => ({ default: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() }, apiClient: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() } }))

import { duplicate } from '@/api/admin/accounts'

const keyOf = (callIndex: number): string => post.mock.calls[callIndex][2].headers['Idempotency-Key']

describe('duplicate account API', () => {
  beforeEach(() => {
    post.mockReset()
    globalThis.sessionStorage?.clear()
  })

  it('posts to the duplicate endpoint with an Idempotency-Key and returns the copy', async () => {
    const copy = { id: 8, name: 'Source (Copy)', status: 'disabled', schedulable: false }
    post.mockResolvedValueOnce({ data: copy })

    const result = await duplicate(3)

    expect(post).toHaveBeenCalledWith('/admin/accounts/3/duplicate', undefined, {
      headers: { 'Idempotency-Key': expect.stringMatching(/^account-duplicate-3-/) }
    })
    expect(result).toEqual(copy)
  })

  it('reuses the key after an ambiguous failure and rotates it after a definitive 400', async () => {
    post.mockRejectedValueOnce({ status: 503, reason: 'IDEMPOTENCY_STORE_UNAVAILABLE' })
    post.mockResolvedValueOnce({ data: { id: 9 } })
    post.mockRejectedValueOnce({ status: 400, reason: 'BAD_REQUEST' })
    post.mockResolvedValueOnce({ data: { id: 10 } })

    await expect(duplicate(4)).rejects.toMatchObject({ status: 503 })
    await duplicate(4)
    expect(keyOf(1)).toBe(keyOf(0))

    await expect(duplicate(4)).rejects.toMatchObject({ status: 400 })
    await duplicate(4)
    expect(keyOf(3)).not.toBe(keyOf(2))
  })

  it('keeps the key in sessionStorage so a page reload can replay it', async () => {
    post.mockRejectedValueOnce({ status: 503, reason: 'IDEMPOTENCY_STORE_UNAVAILABLE' })
    await expect(duplicate(12)).rejects.toMatchObject({ status: 503 })

    // 模拟页面刷新：内存 Map 清空，sessionStorage 仍在。
    vi.resetModules()
    const { duplicate: reloaded } = await import('@/api/admin/accounts')
    post.mockResolvedValueOnce({ data: { id: 13 } })
    await reloaded(12)

    expect(keyOf(1)).toBe(keyOf(0))
  })
})
