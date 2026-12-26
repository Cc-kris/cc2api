import type { SyncUpstreamModelsPreviewRequest } from '@/api/admin/accounts'
import { supportsUpstreamModelSync } from '@/constants/platformCatalog'
import { extractApiErrorCode, extractApiErrorMessage } from '@/utils/apiError'

export const MODEL_PREVIEW_PLATFORMS = [
  'anthropic',
  'openai',
  'gemini',
  'antigravity',
  'grok'
] as const

export type ModelPreviewPlatform = (typeof MODEL_PREVIEW_PLATFORMS)[number]

export interface ModelPreviewConfig {
  platform: string
  type: string
  apiKey: string
  baseUrl?: string
  proxyId?: number | null
  modelMapping?: Record<string, string>
  /** Modal visibility / session counter used to invalidate pending previews on close or reopen. */
  resetKey?: string | number | boolean
}

export type ModelPreviewBlockReason =
  | 'type'
  | 'platform'
  | 'missing_api_key'
  | 'invalid_antigravity_gateway'

export interface ModelPreviewReadiness {
  ready: boolean
  reason: ModelPreviewBlockReason | null
}

const MODEL_PREVIEW_PLATFORM_SET: ReadonlySet<string> = new Set(MODEL_PREVIEW_PLATFORMS)

export function isModelPreviewPlatform(platform: string | null | undefined): boolean {
  const normalized = platform?.trim().toLowerCase()
  if (!normalized || !MODEL_PREVIEW_PLATFORM_SET.has(normalized)) return false
  return supportsUpstreamModelSync(normalized)
}

export function getModelPreviewUnsupportedReason(params: {
  platform?: string | null
  type?: string | null
}): 'type' | 'platform' | null {
  const type = params.type?.trim().toLowerCase() ?? ''
  if (type !== 'apikey') return 'type'
  if (!isModelPreviewPlatform(params.platform)) return 'platform'
  return null
}

/**
 * Matches backend Antigravity gateway requirement:
 * HTTPS URL without userinfo/query/fragment, not official cloudcode-pa.googleapis.com,
 * and path ending in /antigravity.
 */
export function isValidAntigravityPreviewGatewayUrl(rawUrl: string | null | undefined): boolean {
  const trimmed = rawUrl?.trim() ?? ''
  if (!trimmed || trimmed.includes('?') || trimmed.includes('#')) return false
  let parsed: URL
  try {
    parsed = new URL(trimmed)
  } catch {
    return false
  }
  if (parsed.protocol !== 'https:') return false
  if (parsed.username || parsed.password || parsed.search || parsed.hash) return false
  const hostname = parsed.hostname.toLowerCase()
  if (!hostname || hostname.endsWith('cloudcode-pa.googleapis.com')) return false
  const normalizedPath = parsed.pathname.replace(/\/+$/, '')
  return normalizedPath.endsWith('/antigravity')
}

export function getModelPreviewReadiness(params: {
  platform?: string | null
  type?: string | null
  apiKey?: string | null
  baseUrl?: string | null
}): ModelPreviewReadiness {
  const unsupported = getModelPreviewUnsupportedReason({
    platform: params.platform,
    type: params.type
  })
  if (unsupported) {
    return { ready: false, reason: unsupported }
  }
  const apiKey = params.apiKey?.trim() ?? ''
  if (!apiKey) {
    return { ready: false, reason: 'missing_api_key' }
  }
  const platform = params.platform?.trim().toLowerCase()
  if (platform === 'antigravity' && !isValidAntigravityPreviewGatewayUrl(params.baseUrl)) {
    return { ready: false, reason: 'invalid_antigravity_gateway' }
  }
  return { ready: true, reason: null }
}

export function buildModelPreviewPayload(
  config: Pick<ModelPreviewConfig, 'platform' | 'type' | 'apiKey' | 'baseUrl' | 'proxyId' | 'modelMapping'>
): SyncUpstreamModelsPreviewRequest {
  const payload: SyncUpstreamModelsPreviewRequest = {
    platform: config.platform.trim().toLowerCase(),
    type: config.type.trim().toLowerCase(),
    api_key: config.apiKey.trim()
  }
  const baseUrl = config.baseUrl?.trim()
  if (baseUrl) {
    payload.base_url = baseUrl
  }
  if (typeof config.proxyId === 'number' && Number.isInteger(config.proxyId) && config.proxyId > 0) {
    payload.proxy_id = config.proxyId
  }
  if (config.modelMapping && Object.keys(config.modelMapping).length > 0) {
    payload.model_mapping = { ...config.modelMapping }
  }
  return payload
}

export function redactPreviewSecret(message: string, secret?: string | null): string {
  const trimmedSecret = secret?.trim()
  if (!trimmedSecret || !message) return message
  return message.split(trimmedSecret).join('[REDACTED]')
}

export function formatModelPreviewError(
  error: unknown,
  t: (key: string, params?: Record<string, unknown>) => string,
  apiKey?: string | null
): string {
  const status =
    error && typeof error === 'object' && 'status' in error
      ? (error as { status?: number }).status
      : undefined
  const code = extractApiErrorCode(error)

  if (status === 403 || code === 'FORBIDDEN') {
    return t('admin.accounts.previewUpstreamModelsForbidden')
  }
  if (code === 'unsupported') {
    return t('admin.accounts.previewUpstreamModelsUnsupported')
  }
  if (status === 502 || code === 'upstream') {
    return t('admin.accounts.previewUpstreamModelsUpstreamError')
  }
  if (code === 'invalid_request') {
    return t('admin.accounts.previewUpstreamModelsInvalidRequest')
  }
  if (code === 'configuration') {
    const raw = extractApiErrorMessage(error, '')
    const safe = redactPreviewSecret(raw, apiKey)
    return safe
      ? t('admin.accounts.previewUpstreamModelsError', { message: safe })
      : t('admin.accounts.previewUpstreamModelsConfigError')
  }

  const fallback = t('admin.accounts.previewUpstreamModelsFailed')
  const raw = extractApiErrorMessage(error, fallback)
  const safe = redactPreviewSecret(raw, apiKey)
  if (!safe || safe === fallback) return fallback
  return t('admin.accounts.previewUpstreamModelsError', { message: safe })
}

export function sanitizePreviewModels(rawModels: unknown, apiKey?: string | null): string[] {
  if (!Array.isArray(rawModels)) return []
  const secret = apiKey?.trim() ?? ''
  const seen = new Set<string>()
  const result: string[] = []
  for (const item of rawModels) {
    if (typeof item !== 'string') continue
    const id = item.trim()
    if (!id || seen.has(id)) continue
    if (secret && id.includes(secret)) continue
    seen.add(id)
    result.push(id)
  }
  return result
}
