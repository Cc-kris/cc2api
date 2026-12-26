import { beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '../client'
import { getAll, getAllWithCount, list } from '../admin/proxies'

vi.mock('../client', () => ({
  apiClient: { get: vi.fn() },
}))

const proxy = {
  id: 1,
  name: 'edge',
  protocol: 'https',
  host: 'proxy.example.test',
  port: 443,
  username: '',
  status: 'active',
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
}
const paginated = { items: [proxy], total: 1, page: 1, page_size: 20, pages: 1 }
const getMock = vi.mocked(apiClient.get)

describe('admin proxy list response validation', () => {
  beforeEach(() => getMock.mockReset())

  it('accepts valid paginated records and a valid empty page', async () => {
    getMock.mockResolvedValueOnce({ data: paginated } as never)
    await expect(list()).resolves.toEqual(paginated)
    getMock.mockResolvedValueOnce({ data: { ...paginated, items: [], total: 0 } } as never)
    await expect(list()).resolves.toEqual({ ...paginated, items: [], total: 0 })
  })

  it.each([null, {}, { ...paginated, items: {} }, { ...paginated, items: [null] }, { ...paginated, page: 0 }])(
    'rejects malformed paginated response %#', async (data) => {
      getMock.mockResolvedValueOnce({ data } as never)
      await expect(list()).rejects.toThrow('Invalid paginated proxy response')
    }
  )

  it('accepts valid all-proxy arrays including empty arrays', async () => {
    getMock.mockResolvedValueOnce({ data: [proxy] } as never)
    await expect(getAll()).resolves.toEqual([proxy])
    getMock.mockResolvedValueOnce({ data: [] } as never)
    await expect(getAllWithCount()).resolves.toEqual([])
  })

  it.each([null, {}, [null], [{ ...proxy, port: '443' }]])(
    'rejects malformed all-proxy response %#', async (data) => {
      getMock.mockResolvedValueOnce({ data } as never)
      await expect(getAll()).rejects.toThrow('Invalid proxy list response')
    }
  )

  it('validates with-count responses too', async () => {
    getMock.mockResolvedValueOnce({ data: {} } as never)
    await expect(getAllWithCount()).rejects.toThrow('Invalid proxy list response')
  })
})
