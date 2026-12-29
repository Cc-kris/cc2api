/**
 * Admin Channel Monitor API endpoints
 * Handles channel monitor (uptime/health) management for administrators
 */

import { apiClient } from '../client'

export type Provider = 'openai' | 'anthropic' | 'gemini' | 'grok' | 'antigravity' | 'kimi' | 'zhipu' | 'deepseek' | 'minimax' | 'opencode_go'
export type MonitorStatus = 'operational' | 'degraded' | 'failed' | 'error'
export type MonitorHealthWindowStatus = 'known' | 'unknown'

export interface MonitorHealthWindow {
  days: number
  status: MonitorHealthWindowStatus
  availability_pct: number | null
  sample_count: number
  minimum_sample: number
}

export type BodyOverrideMode = 'off' | 'merge' | 'replace'
export type APIMode = 'chat_completions' | 'responses'
export type MonitorMode = 'active' | 'passive' | 'quota'

// Administrative windows reflect the account usage source, not the public aliases.
export interface ChannelMonitorQuotaWindow {
  window: string
  utilization: number | null
  resets_at?: string | null
}

export interface ChannelMonitorQuotaSnapshot {
  state: string
  updated_at?: string | null
  summary?: Record<string, unknown>
  quota_summary?: ChannelMonitorQuotaWindow[]
}

export interface ChannelMonitor {
  id: number
  name: string
  provider: Provider
  mode: MonitorMode
  account_id?: number | null
  api_mode: APIMode
  endpoint: string
  api_key_masked: string
  /**
   * True when the stored encrypted API key cannot be decrypted (e.g. the
   * encryption key has changed). Admin must re-edit the monitor to provide
   * a fresh key. Backend skips checks for these monitors.
   */
  api_key_decrypt_failed?: boolean
  primary_model: string
  extra_models: string[]
  group_name: string
  enabled: boolean
  interval_seconds: number
  /** Random scheduling jitter in seconds; 0 keeps a fixed interval. */
  jitter_seconds: number
  last_checked_at: string | null
  created_by: number
  created_at: string
  updated_at: string
  /** Latest status of the primary model (empty when no history yet) */
  primary_status: MonitorStatus | ''
  /** Latest latency of the primary model in ms (null when no history yet) */
  primary_latency_ms: number | null
  /** Primary model 7-day availability percentage (0-100) */
  availability_7d: number
  /** Independent health windows (7/15/30d) gated by minimum sample size */
  health_windows?: MonitorHealthWindow[]
  /** Latest status per extra model (used for hover tooltip) */
  extra_models_status: ExtraModelStatus[]
  /** 请求自定义快照字段（高级设置） */
  template_id: number | null
  extra_headers: Record<string, string>
  body_override_mode: BodyOverrideMode
  body_override: Record<string, unknown> | null
  quota_snapshot?: ChannelMonitorQuotaSnapshot | null
}

export interface ChannelMonitorAccountOption { id: number; name: string; platform: string; status: string }

export async function searchChannelMonitorAccounts(
  params: { provider?: string; search?: string; page?: number; page_size?: number },
  signal?: AbortSignal,
) {
  const { data } = await apiClient.get<{ items: ChannelMonitorAccountOption[]; total: number }>("/admin/channel-monitors/accounts", { params, signal })
  return data
}

export interface ExtraModelStatus {
  model: string
  status: MonitorStatus | ''
  latency_ms: number | null
  health_windows?: MonitorHealthWindow[]
}

export interface ListParams {
  page?: number
  page_size?: number
  provider?: Provider
  enabled?: boolean
  search?: string
}

export interface ListResponse {
  items: ChannelMonitor[]
  total: number
  page: number
  page_size: number
  pages: number
}

export interface CreateParams {
  name: string
  provider: Provider
  mode?: MonitorMode
  /** Positive ID binds; omission or null creates without a binding. */
  account_id?: number | null
  api_mode?: APIMode
  /** 探活模式必填（可含路径前缀的 HTTPS base URL）；quota 模式可留空 */
  endpoint: string
  api_key: string
  primary_model: string
  extra_models?: string[]
  group_name?: string
  enabled?: boolean
  interval_seconds: number
  jitter_seconds?: number
  template_id?: number | null
  extra_headers?: Record<string, string>
  body_override_mode?: BodyOverrideMode
  body_override?: Record<string, unknown> | null
}

// Update request: api_key 空串 = 不修改；clear_template=true 时把 template_id 置空
export type UpdateParams = Partial<CreateParams> & {
  clear_template?: boolean
}

export interface CheckResult {
  model: string
  status: MonitorStatus
  latency_ms: number | null
  ping_latency_ms: number | null
  message: string
  checked_at: string
}

export interface RunNowResponse {
  results: CheckResult[]
}

export interface HistoryItem {
  id: number
  model: string
  status: MonitorStatus
  latency_ms: number | null
  ping_latency_ms: number | null
  message: string
  checked_at: string
}

export interface HistoryParams {
  model?: string
  limit?: number
}

export interface HistoryResponse {
  items: HistoryItem[]
}

export interface ImportAccountsResponse {
  total_accounts: number
  created: number
  skipped_duplicate: number
  skipped_unsupported: number
}

/**
 * List channel monitors with pagination and filters
 */
export async function list(
  params: ListParams = {},
  options?: { signal?: AbortSignal }
): Promise<ListResponse> {
  const { data } = await apiClient.get<ListResponse>('/admin/channel-monitors', {
    params,
    signal: options?.signal,
  })
  return data
}

/**
 * Get a channel monitor by ID
 */
export async function get(id: number): Promise<ChannelMonitor> {
  const { data } = await apiClient.get<ChannelMonitor>(`/admin/channel-monitors/${id}`)
  return data
}

/**
 * Create a new channel monitor
 */
export async function create(params: CreateParams): Promise<ChannelMonitor> {
  const { data } = await apiClient.post<ChannelMonitor>('/admin/channel-monitors', params)
  return data
}

/**
 * Create channel monitors from existing upstream accounts.
 */
export async function importAccounts(): Promise<ImportAccountsResponse> {
  const { data } = await apiClient.post<ImportAccountsResponse>('/admin/channel-monitors/import-accounts')
  return data
}

/**
 * Update an existing channel monitor.
 * api_key field: empty string means "do not modify".
 */
export async function update(id: number, params: UpdateParams): Promise<ChannelMonitor> {
  const { data } = await apiClient.put<ChannelMonitor>(`/admin/channel-monitors/${id}`, params)
  return data
}

/**
 * Delete a channel monitor
 */
export async function del(id: number): Promise<void> {
  await apiClient.delete(`/admin/channel-monitors/${id}`)
}

/**
 * Trigger an immediate manual check for a channel monitor.
 * Returns the latest check results for primary + extra models.
 */
export async function runNow(id: number): Promise<RunNowResponse> {
  const { data } = await apiClient.post<RunNowResponse>(`/admin/channel-monitors/${id}/run`)
  return data
}

/**
 * List historical check results for a monitor.
 */
export async function listHistory(
  id: number,
  params: HistoryParams = {}
): Promise<HistoryResponse> {
  const { data } = await apiClient.get<HistoryResponse>(
    `/admin/channel-monitors/${id}/history`,
    { params }
  )
  return data
}

/**
 * Duplicate a channel monitor as an inactive copy. The copy keeps its mode,
 * bound account, template and request overrides; the API key is re-encrypted
 * and never returned in plaintext.
 *
 * The Idempotency-Key is persisted per monitor so a retry after an ambiguous
 * failure (network error or 5xx) replays the committed copy instead of creating
 * another one. It is cleared after a definitive 4xx.
 */
const duplicateOperationKeys = new Map<string, string>()

function duplicateStorageKey(id: number): string {
  return `sub2api:admin:channel-monitor-duplicate:${id}`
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
 * A 4xx the server definitively rejected releases the key. Both monitor
 * duplicate conflicts are definitive: retrying the same key against a deleted
 * source or copy can only fail again. 5xx and network failures are ambiguous.
 */
function isDefinitiveDuplicateFailure(error: unknown): boolean {
  if (typeof error !== 'object' || !error) return false
  const { status, reason } = error as { status?: unknown; reason?: unknown }
  // 409 有两种：IDEMPOTENCY_IN_PROGRESS 是「还没结束」，必须沿用旧 key；
  // 只有源/副本已删除这种终态冲突才轮换 key。
  if (status === 409) {
    return reason !== 'IDEMPOTENCY_IN_PROGRESS'
  }
  return status === 400 || status === 404
}

export async function duplicate(id: number): Promise<ChannelMonitor> {
  const storageKey = duplicateStorageKey(id)
  let idempotencyKey = duplicateOperationKeys.get(storageKey) ?? readStoredDuplicateKey(storageKey)
  if (!idempotencyKey) {
    const requestID =
      globalThis.crypto?.randomUUID?.() ?? `${Date.now()}-${Math.random().toString(36).slice(2)}`
    idempotencyKey = `channel-monitor-duplicate-${id}-${requestID}`
  }
  duplicateOperationKeys.set(storageKey, idempotencyKey)
  writeStoredDuplicateKey(storageKey, idempotencyKey)

  const clearKey = () => {
    duplicateOperationKeys.delete(storageKey)
    writeStoredDuplicateKey(storageKey, null)
  }

  try {
    const { data } = await apiClient.post<ChannelMonitor>(`/admin/channel-monitors/${id}/duplicate`, undefined, {
      headers: { 'Idempotency-Key': idempotencyKey },
    })
    clearKey()
    return data
  } catch (error) {
    if (isDefinitiveDuplicateFailure(error)) clearKey()
    throw error
  }
}

export const channelMonitorAPI = {
  list,
  get,
  create,
  importAccounts,
  update,
  del,
  duplicate,
  runNow,
  listHistory,
}

export default channelMonitorAPI
