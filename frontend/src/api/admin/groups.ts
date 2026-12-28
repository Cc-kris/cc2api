/**
 * Admin Groups API endpoints
 * Handles API key group management for administrators
 */

import { apiClient } from '../client'
import type {
  AdminGroup,
  SimpleModeGroupResponse,
  GroupPlatform,
  CompositeModelRoute,
  CompositeModelRouteInput,
  CompositeRoutePreview,
  CompositeRoutePreviewRequest,
  CreateGroupRequest,
  UpdateGroupRequest,
  PaginatedResponse
} from '@/types'

/**
 * List all groups with pagination
 * @param page - Page number (default: 1)
 * @param pageSize - Items per page (default: 20)
 * @param filters - Optional filters (platform, status, is_exclusive, search)
 * @returns Paginated list of groups
 */
export async function list<T extends SimpleModeGroupResponse = AdminGroup>(
  page: number = 1,
  pageSize: number = 20,
  filters?: {
    platform?: GroupPlatform
    status?: 'active' | 'inactive'
    is_exclusive?: boolean
    search?: string
    sort_by?: string
    sort_order?: 'asc' | 'desc'
  },
  options?: {
    signal?: AbortSignal
  }
): Promise<PaginatedResponse<T>> {
  const { data } = await apiClient.get<PaginatedResponse<T>>('/admin/groups', {
    params: {
      page,
      page_size: pageSize,
      ...filters
    },
    signal: options?.signal
  })
  return data
}

/**
 * Get all active groups (without pagination)
 * @param platform - Optional platform filter
 * @returns List of all active groups
 */
export interface GetAllGroupsFilters {
  subscription_type?: 'standard' | 'subscription'
}

export function getAll(platform?: GroupPlatform, filters?: GetAllGroupsFilters): Promise<AdminGroup[]>
export function getAll<T extends SimpleModeGroupResponse>(platform?: GroupPlatform, filters?: GetAllGroupsFilters): Promise<T[]>
export async function getAll<T extends SimpleModeGroupResponse>(platform?: GroupPlatform, filters?: GetAllGroupsFilters): Promise<T[]> {
  const params = {
    ...(platform ? { platform } : {}),
    ...filters
  }
  const { data } = await apiClient.get<T[]>('/admin/groups/all', {
    params: Object.keys(params).length > 0 ? params : undefined
  })
  return data
}

/**
 * Get active groups by platform
 * @param platform - Platform to filter by
 * @returns List of groups for the specified platform
 */
export async function getByPlatform(platform: GroupPlatform): Promise<AdminGroup[]> {
  return getAll(platform)
}

/**
 * Get group by ID
 * @param id - Group ID
 * @returns Group details
 */
export async function getById(id: number): Promise<AdminGroup> {
  const { data } = await apiClient.get<AdminGroup>(`/admin/groups/${id}`)
  return data
}

/**
 * Get candidate models for custom /v1/models list.
 * id=0 returns platform default models for create flow.
 */
export async function getModelsListCandidates(
  id: number,
  platform?: GroupPlatform
): Promise<string[]> {
  const { data } = await apiClient.get<{ models: string[] }>(
    `/admin/groups/${id}/models-list-candidates`,
    {
      params: platform ? { platform } : undefined
    }
  )
  return data.models || []
}

/**
 * Create new group
 * @param groupData - Group data
 * @returns Created group
 */
export async function create<T extends SimpleModeGroupResponse = AdminGroup>(groupData: CreateGroupRequest): Promise<T> {
  const { data } = await apiClient.post<T>('/admin/groups', groupData)
  return data
}

/**
 * Duplicate a group as an inactive copy. The Idempotency-Key is kept after
 * ambiguous failures (network error, 5xx) so a retry replays the committed copy
 * instead of creating another group. It is cleared after a definitive 4xx.
 */
const duplicateOperationKeys = new Map<string, string>()

function getCurrentAdminID(): string | null {
  try {
    const rawUser = globalThis.localStorage?.getItem('auth_user')
    if (!rawUser) return null
    const user: unknown = JSON.parse(rawUser)
    if (typeof user !== 'object' || user === null) return null
    const id = (user as { id?: unknown }).id
    if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) return null
    return String(id)
  } catch {
    return null
  }
}

function duplicateStorageKey(adminID: string, id: number): string {
  return `sub2api:admin:group-duplicate:${adminID}:${id}`
}

function readStoredDuplicateKey(storageKey: string): string | null {
  try {
    return globalThis.sessionStorage?.getItem(storageKey) ?? null
  } catch {
    return null
  }
}

function writeStoredDuplicateKey(storageKey: string, key: string | null): void {
  try {
    if (key) globalThis.sessionStorage?.setItem(storageKey, key)
    else globalThis.sessionStorage?.removeItem(storageKey)
  } catch {
    // In-memory key reuse still works when session storage is unavailable.
  }
}

/**
 * The response interceptor rejects with a flat object { status, code, reason, message }.
 * Only a 4xx that the server definitively rejected releases the key. A 409 is
 * definitive only when its reason is GROUP_EXISTS. An in-progress 409
 * (IDEMPOTENCY_IN_PROGRESS), a 409 without a parseable reason, and 5xx or network
 * failures are ambiguous, so the key is kept for the retry.
 */
function isDefinitiveDuplicateFailure(error: unknown): boolean {
  if (typeof error !== 'object' || !error) return false
  const { status, reason } = error as { status?: unknown; reason?: unknown }
  return status === 400 || status === 404 || (status === 409 && reason === 'GROUP_EXISTS')
}

export async function duplicate(id: number): Promise<AdminGroup> {
  const adminID = getCurrentAdminID()
  const storageKey = adminID ? duplicateStorageKey(adminID, id) : null
  let idempotencyKey = storageKey
    ? duplicateOperationKeys.get(storageKey) ?? readStoredDuplicateKey(storageKey)
    : null
  if (!idempotencyKey) {
    const requestID =
      globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
    idempotencyKey = `group-duplicate-${adminID ?? 'unknown-admin'}-${id}-${requestID}`
  }
  if (storageKey) {
    duplicateOperationKeys.set(storageKey, idempotencyKey)
    writeStoredDuplicateKey(storageKey, idempotencyKey)
  }

  const clearKey = () => {
    if (!storageKey) return
    duplicateOperationKeys.delete(storageKey)
    writeStoredDuplicateKey(storageKey, null)
  }

  try {
    const { data } = await apiClient.post<AdminGroup>(`/admin/groups/${id}/duplicate`, undefined, {
      headers: { 'Idempotency-Key': idempotencyKey }
    })
    clearKey()
    return data
  } catch (error: any) {
    if (isDefinitiveDuplicateFailure(error)) clearKey()
    throw error
  }
}

/**
 * Update group
 * @param id - Group ID
 * @param updates - Fields to update
 * @returns Updated group
 */
export async function update<T extends SimpleModeGroupResponse = AdminGroup>(id: number, updates: UpdateGroupRequest): Promise<T> {
  const { data } = await apiClient.put<T>(`/admin/groups/${id}`, updates)
  return data
}

/**
 * Delete group
 * @param id - Group ID
 * @returns Success confirmation
 */
export async function deleteGroup(id: number): Promise<{ message: string }> {
  const { data } = await apiClient.delete<{ message: string }>(`/admin/groups/${id}`)
  return data
}

/**
 * Toggle group status
 * @param id - Group ID
 * @param status - New status
 * @returns Updated group
 */
export async function toggleStatus(id: number, status: 'active' | 'inactive'): Promise<AdminGroup> {
  return update(id, { status })
}

/**
 * Get group statistics
 * @param id - Group ID
 * @returns Group usage statistics
 */
export async function getStats(id: number): Promise<{
  total_api_keys: number
  active_api_keys: number
  total_requests: number
  total_cost: number
}> {
  const { data } = await apiClient.get<{
    total_api_keys: number
    active_api_keys: number
    total_requests: number
    total_cost: number
  }>(`/admin/groups/${id}/stats`)
  return data
}

/**
 * Get API keys in a group
 * @param id - Group ID
 * @param page - Page number
 * @param pageSize - Items per page
 * @returns Paginated list of API keys in the group
 */
export async function getGroupApiKeys(
  id: number,
  page: number = 1,
  pageSize: number = 20
): Promise<PaginatedResponse<any>> {
  const { data } = await apiClient.get<PaginatedResponse<any>>(`/admin/groups/${id}/api-keys`, {
    params: { page, page_size: pageSize }
  })
  return data
}

/** List the public route registry for a composite group. */
export async function listCompositeRoutes(id: number): Promise<CompositeModelRoute[]> {
  const { data } = await apiClient.get<CompositeModelRoute[]>(`/admin/groups/${id}/composite-routes`)
  return data
}

/** Create a route; omitted fields intentionally use the backend defaults. */
export async function createCompositeRoute(
  id: number,
  route: CompositeModelRouteInput
): Promise<CompositeModelRoute> {
  const { data } = await apiClient.post<CompositeModelRoute>(
    `/admin/groups/${id}/composite-routes`,
    route
  )
  return data
}

/**
 * Update only fields explicitly present in the caller's object.  In
 * particular, this preserves enabled=false and priority=0 without adding
 * defaults from a form state object.
 */
export async function updateCompositeRoute(
  id: number,
  routeId: number,
  route: CompositeModelRouteInput
): Promise<CompositeModelRoute> {
  const explicitFields = Object.fromEntries(
    Object.entries(route).filter(([, value]) => value !== undefined)
  ) as CompositeModelRouteInput
  const { data } = await apiClient.put<CompositeModelRoute>(
    `/admin/groups/${id}/composite-routes/${routeId}`,
    explicitFields
  )
  return data
}

export interface DeletedCompositeRoute {
  id: number
  deleted: boolean
}

export async function deleteCompositeRoute(id: number, routeId: number): Promise<DeletedCompositeRoute> {
  const { data } = await apiClient.delete<DeletedCompositeRoute>(
    `/admin/groups/${id}/composite-routes/${routeId}`
  )
  return data
}

export async function previewCompositeRoute(
  id: number,
  request: CompositeRoutePreviewRequest
): Promise<CompositeRoutePreview> {
  const { data } = await apiClient.post<CompositeRoutePreview>(
    `/admin/groups/${id}/composite-routes/preview`,
    request
  )
  return data
}

/**
 * Rate multiplier entry for a user in a group
 */
export interface GroupRateMultiplierEntry {
  user_id: number
  user_name: string
  user_email: string
  user_notes: string
  user_status: string
  rate_multiplier?: number | null
  rpm_override?: number | null
}

/**
 * Get rate multipliers for users in a group
 * @param id - Group ID
 * @returns List of user rate multiplier entries
 */
export async function getGroupRateMultipliers(id: number): Promise<GroupRateMultiplierEntry[]> {
  const { data } = await apiClient.get<GroupRateMultiplierEntry[]>(
    `/admin/groups/${id}/rate-multipliers`
  )
  return data
}

/**
 * Update group sort orders
 * @param updates - Array of { id, sort_order } objects
 * @returns Success confirmation
 */
export async function updateSortOrder(
  updates: Array<{ id: number; sort_order: number }>
): Promise<{ message: string }> {
  const { data } = await apiClient.put<{ message: string }>('/admin/groups/sort-order', {
    updates
  })
  return data
}

/**
 * Clear all rate multipliers for a group
 * @param id - Group ID
 * @returns Success confirmation
 */
export async function clearGroupRateMultipliers(id: number): Promise<{ message: string }> {
  const { data } = await apiClient.delete<{ message: string }>(`/admin/groups/${id}/rate-multipliers`)
  return data
}

/**
 * Batch set rate multipliers for users in a group
 * Only touches rate_multiplier column; preserves rpm_override on existing rows.
 */
export async function batchSetGroupRateMultipliers(
  id: number,
  entries: Array<{ user_id: number; rate_multiplier: number }>
): Promise<{ message: string }> {
  const { data } = await apiClient.put<{ message: string }>(
    `/admin/groups/${id}/rate-multipliers`,
    { entries }
  )
  return data
}

/**
 * RPM override entry for a user in a group
 */
export interface GroupRPMOverrideEntry {
  user_id: number
  user_name: string
  user_email: string
  user_notes: string
  user_status: string
  rpm_override: number
}

/**
 * Get RPM overrides for users in a group (subset of rate-multipliers endpoint).
 */
export async function getGroupRPMOverrides(id: number): Promise<GroupRPMOverrideEntry[]> {
  const { data } = await apiClient.get<GroupRateMultiplierEntry[]>(
    `/admin/groups/${id}/rate-multipliers`
  )
  return data
    .filter(e => e.rpm_override != null)
    .map(e => ({
      user_id: e.user_id,
      user_name: e.user_name,
      user_email: e.user_email,
      user_notes: e.user_notes,
      user_status: e.user_status,
      rpm_override: e.rpm_override as number
    }))
}

/**
 * Batch set RPM overrides for users in a group.
 * Only touches rpm_override column; preserves rate_multiplier on existing rows.
 */
export async function batchSetGroupRPMOverrides(
  id: number,
  entries: Array<{ user_id: number; rpm_override: number }>
): Promise<{ message: string }> {
  const { data } = await apiClient.put<{ message: string }>(
    `/admin/groups/${id}/rpm-overrides`,
    { entries }
  )
  return data
}

/**
 * Clear all RPM overrides for a group (preserves rate_multiplier).
 */
export async function clearGroupRPMOverrides(id: number): Promise<{ message: string }> {
  const { data } = await apiClient.delete<{ message: string }>(`/admin/groups/${id}/rpm-overrides`)
  return data
}

/**
 * Get usage summary (today, yesterday, this week, this month, and cumulative cost)
 * for all groups using the server-configured IANA timezone.
 */
export async function getUsageSummary(): Promise<GroupUsageSummary[]> {
  const { data } = await apiClient.get<GroupUsageSummary[]>('/admin/groups/usage-summary')
  return data
}

export interface GroupUsageSummary {
  group_id: number
  today_cost: number
  total_cost: number
  yesterday_cost?: number | null
  this_week_cost?: number | null
  this_month_cost?: number | null
  group_usage_source?: 'rollup' | 'realtime' | 'realtime_bootstrapping' | 'degraded' | string
}

/**
 * Get capacity summary (concurrency/sessions/RPM) for all active groups
 */
export async function getCapacitySummary(): Promise<
  { group_id: number; concurrency_used: number; concurrency_max: number; sessions_used: number; sessions_max: number; rpm_used: number; rpm_max: number }[]
> {
  const { data } = await apiClient.get<
    { group_id: number; concurrency_used: number; concurrency_max: number; sessions_used: number; sessions_max: number; rpm_used: number; rpm_max: number }[]
  >('/admin/groups/capacity-summary')
  return data
}

/**
 * Live attestation capability reported by the server runtime.
 */
export interface LiveCapability {
  supported: boolean
  reason?: string
}

let liveCapabilityCache: LiveCapability | null = null
let liveCapabilityInFlight: Promise<LiveCapability> | null = null
let liveCapabilityGeneration = 0

export function clearLiveCapabilityCache(): void {
  liveCapabilityGeneration += 1
  liveCapabilityCache = null
  liveCapabilityInFlight = null
}

/**
 * Check whether the server runtime supports Live attestation.
 * Deduplicates concurrent requests, isolates invalidated/forced generations,
 * and validates that the payload includes a boolean supported flag.
 */
export async function getLiveCapability(options?: { force?: boolean }): Promise<LiveCapability> {
  if (!options?.force && liveCapabilityCache !== null) {
    return liveCapabilityCache
  }
  if (!options?.force && liveCapabilityInFlight) {
    return liveCapabilityInFlight
  }
  if (options?.force) {
    liveCapabilityGeneration += 1
    liveCapabilityInFlight = null
  }
  const generation = liveCapabilityGeneration
  const request = apiClient
    .get<LiveCapability>('/admin/groups/live-capability')
    .then(({ data }) => {
      if (typeof data?.supported !== 'boolean') {
        throw new Error('Invalid live capability response: supported must be a boolean')
      }
      const normalized: LiveCapability = {
        supported: data.supported,
        ...(typeof data.reason === 'string' && data.reason ? { reason: data.reason } : {})
      }
      if (generation === liveCapabilityGeneration) {
        liveCapabilityCache = normalized
      }
      return normalized
    })
    .finally(() => {
      if (liveCapabilityInFlight === request) {
        liveCapabilityInFlight = null
      }
    })
  liveCapabilityInFlight = request
  return request
}

export const groupsAPI = {
  list,
  getAll,
  getByPlatform,
  getById,
  getModelsListCandidates,
  getLiveCapability,
  create,
  duplicate,
  update,
  delete: deleteGroup,
  toggleStatus,
  getStats,
  getGroupApiKeys,
  listCompositeRoutes,
  createCompositeRoute,
  updateCompositeRoute,
  deleteCompositeRoute,
  previewCompositeRoute,
  getGroupRateMultipliers,
  clearGroupRateMultipliers,
  batchSetGroupRateMultipliers,
  getGroupRPMOverrides,
  clearGroupRPMOverrides,
  batchSetGroupRPMOverrides,
  updateSortOrder,
  getUsageSummary,
  getCapacitySummary
}

export default groupsAPI
