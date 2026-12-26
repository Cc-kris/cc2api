import { describe, expect, it, vi } from 'vitest'
import { collectFilteredAccountIds } from '../accountSelection'

const rows = (start: number, count: number) => Array.from({ length: count }, (_, index) => ({ id: start + index }))

describe('collectFilteredAccountIds', () => {
  it('fetches every page from one filter snapshot without score fields', async () => {
    const fetchPage = vi.fn(async (page: number, size: number, filters: Record<string, unknown>) => {
      expect(size).toBe(100)
      expect(filters).toMatchObject({ platform: 'openai', lite: '1', include_scheduler_score: false })
      return { items: page === 1 ? rows(1, 100) : rows(101, 2), total: 102, pages: 2 }
    })
    await expect(collectFilteredAccountIds({ platform: 'openai' }, fetchPage, () => true)).resolves.toHaveLength(102)
    expect(fetchPage).toHaveBeenCalledTimes(2)
  })

  it('accepts the API pagination envelope for zero matches', async () => {
    const fetchPage = vi.fn(async () => ({ items: [], total: 0, pages: 1 }))
    await expect(collectFilteredAccountIds({}, fetchPage, () => true)).resolves.toEqual([])
    expect(fetchPage).toHaveBeenCalledTimes(1)
  })

  it('rejects over-limit, repeated, and incomplete results', async () => {
    await expect(collectFilteredAccountIds({}, async () => ({ items: [], total: 5001 }), () => true)).rejects.toThrow(/limit/)
    await expect(collectFilteredAccountIds({}, async () => ({ items: [{ id: 1 }, { id: 1 }], total: 2 }), () => true)).rejects.toThrow(/duplicate/)
    await expect(collectFilteredAccountIds({}, async () => ({ items: [{ id: 1 }], total: 2 }), () => true)).rejects.toThrow(/incomplete/)
  })

  it('does not return an obsolete snapshot after invalidation', async () => {
    let release!: (value: { items: { id: number }[]; total: number; pages: number }) => void
    const pending = new Promise<{ items: { id: number }[]; total: number; pages: number }>(resolve => { release = resolve })
    let current = true
    const selection = collectFilteredAccountIds({}, () => pending, () => current)
    current = false
    release({ items: [{ id: 1 }], total: 1, pages: 1 })
    await expect(selection).resolves.toBeNull()
  })
})
