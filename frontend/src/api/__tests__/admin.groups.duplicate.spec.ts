import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))

vi.mock('@/api/client', () => ({ apiClient: { post } }))

import { duplicate } from '@/api/admin/groups'

const storage = new Map<string, string>()
const sessionStore = {
  getItem: (k: string) => storage.get(k) ?? null,
  setItem: (k: string, v: string) => void storage.set(k, v),
  removeItem: (k: string) => void storage.delete(k),
}

const headerKey = (call: number) => post.mock.calls[call][2].headers['Idempotency-Key']
// Matches the rejection shape produced by the response interceptor in src/api/client.ts.
const apiRejection = (status: number, reason?: string) => ({
  status,
  code: status,
  reason,
  message: `HTTP ${status}`,
})
const ok = { data: { id: 8, status: 'inactive' } }

describe('admin groups duplicate client', () => {
  beforeEach(() => {
    post.mockReset()
    storage.clear()
    vi.stubGlobal('sessionStorage', sessionStore)
    vi.stubGlobal('localStorage', {
      getItem: (k: string) => (k === 'auth_user' ? JSON.stringify({ id: 3 }) : null),
      setItem: vi.fn(),
      removeItem: vi.fn(),
    })
  })

  it('posts to the duplicate endpoint with a scoped Idempotency-Key and clears it on success', async () => {
    post.mockResolvedValue(ok)

    await expect(duplicate(7)).resolves.toEqual(ok.data)

    expect(post).toHaveBeenCalledWith('/admin/groups/7/duplicate', undefined, expect.any(Object))
    expect(headerKey(0)).toMatch(/^group-duplicate-3-7-/)
    expect(storage.size).toBe(0)
  })

  it.each([
    ['5xx', apiRejection(500)],
    ['503 store unavailable', apiRejection(503, 'IDEMPOTENCY_STORE_UNAVAILABLE')],
    ['network error without status', { message: 'Network error. Please check your connection.' }],
    ['in-progress 409', apiRejection(409, 'IDEMPOTENCY_IN_PROGRESS')],
    ['409 without a parseable reason', apiRejection(409)],
    ['409 with an unknown reason', apiRejection(409, 'SOMETHING_ELSE')],
  ])('keeps the key and reuses it on retry after %s', async (_label, failure) => {
    post.mockRejectedValueOnce(failure).mockResolvedValueOnce(ok)

    await expect(duplicate(7)).rejects.toEqual(failure)
    expect(storage.size).toBe(1)

    await duplicate(7)

    expect(headerKey(1)).toBe(headerKey(0))
    expect(storage.size).toBe(0)
  })

  it.each([
    ['400', apiRejection(400)],
    ['404 group not found', apiRejection(404, 'GROUP_NOT_FOUND')],
    ['409 group name conflict', apiRejection(409, 'GROUP_EXISTS')],
  ])('clears the key after a definitive %s and starts a new key', async (_label, failure) => {
    post.mockRejectedValueOnce(failure).mockResolvedValueOnce(ok)

    await expect(duplicate(7)).rejects.toEqual(failure)
    expect(storage.size).toBe(0)

    await duplicate(7)

    expect(headerKey(1)).not.toBe(headerKey(0))
  })
})
