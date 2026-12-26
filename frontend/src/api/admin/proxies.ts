/**
 * Admin Proxies API endpoints
 * Handles proxy server management for administrators
 */

import { apiClient } from '../client'
import type {
  Proxy,
  ProxyAccountSummary,
  ProxyQualityCheckResult,
  CreateProxyRequest,
  UpdateProxyRequest,
  PaginatedResponse,
  AdminDataPayload,
  AdminDataImportResult
} from '@/types'

const isProxyRecord = (value: unknown): value is Proxy => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false
  const proxy = value as Record<string, unknown>
  return (
    Number.isSafeInteger(proxy.id) &&
    typeof proxy.name === 'string' &&
    ['http', 'https', 'socks5', 'socks5h'].includes(String(proxy.protocol)) &&
    typeof proxy.host === 'string' &&
    Number.isInteger(proxy.port) && Number(proxy.port) >= 1 && Number(proxy.port) <= 65535 &&
    (typeof proxy.username === 'string' || proxy.username === null) &&
    ['active', 'inactive', 'expired'].includes(String(proxy.status)) &&
    typeof proxy.created_at === 'string' &&
    typeof proxy.updated_at === 'string'
  )
}

const requireProxyList = (value: unknown): Proxy[] => {
  if (!Array.isArray(value) || !value.every(isProxyRecord)) {
    throw new TypeError('Invalid proxy list response')
  }
  return value
}

const requirePaginatedProxies = (value: unknown): PaginatedResponse<Proxy> => {
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    throw new TypeError('Invalid paginated proxy response')
  }
  const page = value as Record<string, unknown>
  if (
    !Array.isArray(page.items) || !page.items.every(isProxyRecord) ||
    !['total', 'page', 'page_size', 'pages'].every(
      (field) => Number.isSafeInteger(page[field]) && Number(page[field]) >= 0
    ) || Number(page.page) < 1 || Number(page.page_size) < 1 || Number(page.pages) < 1
  ) {
    throw new TypeError('Invalid paginated proxy response')
  }
  return value as PaginatedResponse<Proxy>
}

/**
 * List all proxies with pagination
 * @param page - Page number (default: 1)
 * @param pageSize - Items per page (default: 20)
 * @param filters - Optional filters
 * @returns Paginated list of proxies
 */
export async function list(
  page: number = 1,
  pageSize: number = 20,
  filters?: {
    protocol?: string
    status?: 'active' | 'inactive'
    search?: string
    sort_by?: string
    sort_order?: 'asc' | 'desc'
  },
  options?: {
    signal?: AbortSignal
  }
): Promise<PaginatedResponse<Proxy>> {
  const { data } = await apiClient.get<PaginatedResponse<Proxy>>('/admin/proxies', {
    params: {
      page,
      page_size: pageSize,
      ...filters
    },
    signal: options?.signal
  })
  return requirePaginatedProxies(data)
}

/**
 * Get all active proxies (without pagination)
 * @returns List of all active proxies
 */
export async function getAll(): Promise<Proxy[]> {
  const { data } = await apiClient.get<Proxy[]>('/admin/proxies/all')
  return requireProxyList(data)
}

/**
 * Get all active proxies with account count (sorted by creation time desc)
 * @returns List of all active proxies with account count
 */
export async function getAllWithCount(): Promise<Proxy[]> {
  const { data } = await apiClient.get<Proxy[]>('/admin/proxies/all', {
    params: { with_count: 'true' }
  })
  return requireProxyList(data)
}

/**
 * Get proxy by ID
 * @param id - Proxy ID
 * @returns Proxy details
 */
export async function getById(id: number): Promise<Proxy> {
  const { data } = await apiClient.get<Proxy>(`/admin/proxies/${id}`)
  return data
}

/**
 * Create new proxy
 * @param proxyData - Proxy data
 * @returns Created proxy
 */
export async function create(proxyData: CreateProxyRequest): Promise<Proxy> {
  const { data } = await apiClient.post<Proxy>('/admin/proxies', proxyData)
  return data
}

/**
 * Update proxy
 * @param id - Proxy ID
 * @param updates - Fields to update
 * @returns Updated proxy
 */
export async function update(id: number, updates: UpdateProxyRequest): Promise<Proxy> {
  const { data } = await apiClient.put<Proxy>(`/admin/proxies/${id}`, updates)
  return data
}

/**
 * Delete proxy
 * @param id - Proxy ID
 * @returns Success confirmation
 */
export async function deleteProxy(id: number): Promise<{ message: string }> {
  const { data } = await apiClient.delete<{ message: string }>(`/admin/proxies/${id}`)
  return data
}

/**
 * Toggle proxy status
 * @param id - Proxy ID
 * @param status - New status
 * @returns Updated proxy
 */
export async function toggleStatus(id: number, status: 'active' | 'inactive'): Promise<Proxy> {
  return update(id, { status })
}

/**
 * Test proxy connectivity
 * @param id - Proxy ID
 * @returns Test result with IP info
 */
export async function testProxy(id: number): Promise<{
  success: boolean
  message: string
  latency_ms?: number
  ip_address?: string
  city?: string
  region?: string
  country?: string
  country_code?: string
}> {
  const { data } = await apiClient.post<{
    success: boolean
    message: string
    latency_ms?: number
    ip_address?: string
    city?: string
    region?: string
    country?: string
    country_code?: string
  }>(`/admin/proxies/${id}/test`)
  return data
}

/**
 * Check proxy quality across common AI targets
 * @param id - Proxy ID
 * @returns Quality check result
 */
export async function checkProxyQuality(id: number): Promise<ProxyQualityCheckResult> {
  const { data } = await apiClient.post<ProxyQualityCheckResult>(`/admin/proxies/${id}/quality-check`)
  return data
}

/**
 * Get proxy usage statistics
 * @param id - Proxy ID
 * @returns Proxy usage statistics
 */
export async function getStats(id: number): Promise<{
  total_accounts: number
  active_accounts: number
  total_requests: number
  success_rate: number
  average_latency: number
}> {
  const { data } = await apiClient.get<{
    total_accounts: number
    active_accounts: number
    total_requests: number
    success_rate: number
    average_latency: number
  }>(`/admin/proxies/${id}/stats`)
  return data
}

/**
 * Get accounts using a proxy
 * @param id - Proxy ID
 * @returns List of accounts using the proxy
 */
export async function getProxyAccounts(id: number): Promise<ProxyAccountSummary[]> {
  const { data } = await apiClient.get<ProxyAccountSummary[]>(`/admin/proxies/${id}/accounts`)
  return data
}

/**
 * Batch create proxies
 * @param proxies - Array of proxy data to create
 * @returns Creation result with count of created and skipped
 */
export async function batchCreate(
  proxies: Array<{
    protocol: string
    host: string
    port: number
    username?: string
    password?: string
  }>
): Promise<{
  created: number
  skipped: number
}> {
  const { data } = await apiClient.post<{
    created: number
    skipped: number
  }>('/admin/proxies/batch', { proxies })
  return data
}

export const MAX_RESTORE_ACCOUNT_IDS_PER_BATCH = 5000

/**
 * Restore the explicitly selected accounts that expiry fallback moved off this proxy (V09-AC223).
 */
export async function restoreAccounts(
  id: number,
  accountIds: number[]
): Promise<{ restored_ids: number[]; skipped_ids: number[] }> {
  if (!Array.isArray(accountIds)) {
    throw new Error('accountIds must be an array')
  }

  const normalizedIds: number[] = []
  const seen = new Set<number>()
  for (const accountId of accountIds) {
    if (!Number.isSafeInteger(accountId) || accountId <= 0) {
      throw new Error('accountIds must contain only positive safe integers')
    }
    if (!seen.has(accountId)) {
      seen.add(accountId)
      normalizedIds.push(accountId)
    }
  }

  if (normalizedIds.length === 0) {
    throw new Error('accountIds must contain at least one positive safe integer')
  }
  if (normalizedIds.length > MAX_RESTORE_ACCOUNT_IDS_PER_BATCH) {
    throw new Error(`accountIds must contain no more than ${MAX_RESTORE_ACCOUNT_IDS_PER_BATCH} items`)
  }

  const { data } = await apiClient.post<{ restored_ids: number[]; skipped_ids: number[] }>(
    `/admin/proxies/${id}/restore-accounts`,
    { account_ids: normalizedIds }
  )
  return data
}

export async function batchDelete(ids: number[]): Promise<{
  deleted_ids: number[]
  skipped: Array<{ id: number; reason: string }>
}> {
  const { data } = await apiClient.post<{
    deleted_ids: number[]
    skipped: Array<{ id: number; reason: string }>
  }>('/admin/proxies/batch-delete', { ids })
  return data
}

export async function exportData(options?: {
  ids?: number[]
  filters?: {
    protocol?: string
    status?: 'active' | 'inactive'
    search?: string
    sort_by?: string
    sort_order?: 'asc' | 'desc'
  }
}): Promise<AdminDataPayload> {
  const params: Record<string, string> = {}
  if (options?.ids && options.ids.length > 0) {
    params.ids = options.ids.join(',')
  } else if (options?.filters) {
    const { protocol, status, search, sort_by, sort_order } = options.filters
    if (protocol) params.protocol = protocol
    if (status) params.status = status
    if (search) params.search = search
    if (sort_by) params.sort_by = sort_by
    if (sort_order) params.sort_order = sort_order
  }
  const { data } = await apiClient.get<AdminDataPayload>('/admin/proxies/data', { params })
  return data
}

export async function importData(payload: {
  data: AdminDataPayload
}): Promise<AdminDataImportResult> {
  const { data } = await apiClient.post<AdminDataImportResult>('/admin/proxies/data', payload)
  return data
}

export const proxiesAPI = {
  list,
  getAll,
  getAllWithCount,
  getById,
  create,
  update,
  delete: deleteProxy,
  toggleStatus,
  testProxy,
  checkProxyQuality,
  getStats,
  getProxyAccounts,
  restoreAccounts,
  batchCreate,
  batchDelete,
  exportData,
  importData
}

export default proxiesAPI
