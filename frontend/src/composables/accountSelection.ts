export const MAX_ACCOUNT_SELECTION = 5000
export const ACCOUNT_SELECTION_PAGE_SIZE = 100

export interface AccountSelectionPage<T> {
  items: T[]
  total: number
  pages?: number
}

export async function collectFilteredAccountIds<T extends { id: number }>(
  filters: Record<string, unknown>,
  fetchPage: (page: number, pageSize: number, filters: Record<string, unknown>) => Promise<AccountSelectionPage<T>>,
  isCurrent: () => boolean
): Promise<number[] | null> {
  const first = await fetchPage(1, ACCOUNT_SELECTION_PAGE_SIZE, {
    ...filters,
    lite: '1',
    include_scheduler_score: false
  })
  if (!isCurrent()) return null
  if (!Number.isSafeInteger(first.total) || first.total < 0 || first.total > MAX_ACCOUNT_SELECTION) {
    throw new Error('Filtered account selection exceeds the supported limit')
  }
  const pages = Math.max(1, Math.ceil(first.total / ACCOUNT_SELECTION_PAGE_SIZE))
  if (first.pages !== undefined && first.pages !== pages) throw new Error('Account list pagination is inconsistent')
  if (first.items.length !== Math.min(first.total, ACCOUNT_SELECTION_PAGE_SIZE)) throw new Error('Account list is incomplete')

  const ids = new Set<number>()
  const append = (items: T[]) => {
    for (const item of items) {
      if (!Number.isSafeInteger(item.id) || item.id <= 0 || ids.has(item.id)) throw new Error('Account list contains invalid or duplicate IDs')
      ids.add(item.id)
    }
  }
  append(first.items)
  for (let page = 2; page <= pages; page++) {
    const result = await fetchPage(page, ACCOUNT_SELECTION_PAGE_SIZE, {
      ...filters,
      lite: '1',
      include_scheduler_score: false
    })
    if (!isCurrent()) return null
    if (result.total !== first.total || (result.pages !== undefined && result.pages !== pages)) throw new Error('Account list changed during selection')
    if (result.items.length !== Math.min(ACCOUNT_SELECTION_PAGE_SIZE, first.total - (page - 1) * ACCOUNT_SELECTION_PAGE_SIZE)) throw new Error('Account list is incomplete')
    append(result.items)
  }
  if (!isCurrent()) return null
  if (ids.size !== first.total) throw new Error('Account list is incomplete')
  return [...ids]
}
