import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post, get } = vi.hoisted(() => ({
  post: vi.fn(),
  get: vi.fn(),
}))

vi.mock('@/api/client', () => ({
  apiClient: {
    post,
    get,
  },
}))

import { batchTestActive, getById, list, listWithEtag } from '@/api/admin/accounts'

describe('admin accounts api', () => {
  beforeEach(() => {
    post.mockReset()
    get.mockReset()
  })

  it.each([false, true])('passes lite mode, scheduler visibility %s and cancellation to both list APIs', async includeScore => {
    const signal = new AbortController().signal
    const filters = { lite: '1', include_scheduler_score: includeScore, sort_by: 'id', sort_order: 'desc' as const }
    const data = { items: [], total: 0, pages: 0 }
    get.mockResolvedValue({ data, status: 200, headers: { etag: 'fixture-etag' } })
    await expect(list(2, 50, filters, { signal })).resolves.toEqual(data)
    expect(get).toHaveBeenLastCalledWith('/admin/accounts', {
      params: { page: 2, page_size: 50, ...filters }, signal
    })
    await expect(listWithEtag(2, 50, filters, { signal, etag: 'fixture-etag' })).resolves.toEqual({
      notModified: false, etag: 'fixture-etag', data
    })
    expect(get).toHaveBeenLastCalledWith('/admin/accounts', {
      params: { page: 2, page_size: 50, ...filters }, signal,
      headers: { 'If-None-Match': 'fixture-etag' }, validateStatus: expect.any(Function)
    })
  })

  it('keeps a 304 response empty and passes the abort signal to full detail requests', async () => {
    const signal = new AbortController().signal
    get.mockResolvedValueOnce({ status: 304, headers: { etag: 'fixture-etag' } })
    await expect(listWithEtag(1, 20, { lite: '1' }, { signal, etag: 'fixture-etag' })).resolves.toEqual({
      notModified: true, etag: 'fixture-etag', data: null
    })
    get.mockResolvedValueOnce({ data: { id: 1, credentials: {} } })
    await expect(getById(1, signal)).resolves.toEqual({ id: 1, credentials: {} })
    expect(get).toHaveBeenLastCalledWith('/admin/accounts/1', { signal })
    get.mockResolvedValueOnce({ data: { id: 1 } })
    await getById(1)
    expect(get).toHaveBeenLastCalledWith('/admin/accounts/1', undefined)
  })

  it('disables the client timeout for one-click batch account tests', async () => {
    post.mockResolvedValue({ data: { total: 0, passed: 0, failed: 0, results: [] } })

    await batchTestActive()

    expect(post).toHaveBeenCalledWith(
      '/admin/accounts/batch-test-active',
      undefined,
      { timeout: 0 }
    )
  })
})
