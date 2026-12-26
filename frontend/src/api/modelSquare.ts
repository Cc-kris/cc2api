import { apiClient } from './client'
import type { BillingMode } from '@/constants/channel'

export type ModelSquareBillingMode = BillingMode | 'video'

export type ModelSquarePriceUnit =
  | 'per_1m_tokens'
  | 'per_1m_cache_tokens'
  | 'per_request'
  | 'per_image'
  | 'per_second'

export interface ModelSquareUnitPrice {
  original: string
  multiplier_price: string
  unit: ModelSquarePriceUnit
}

export interface ModelSquareFastPrices {
  input: ModelSquareUnitPrice | null
  output: ModelSquareUnitPrice | null
  cache_read: ModelSquareUnitPrice | null
  cache_write_5m: ModelSquareUnitPrice | null
  cache_write_1h: ModelSquareUnitPrice | null
}

export interface ModelSquareTierPrice {
  min_tokens: number
  max_tokens: number | null
  tier_label?: string
  sort_order: number
  input: ModelSquareUnitPrice | null
  output: ModelSquareUnitPrice | null
  cache_read: ModelSquareUnitPrice | null
  cache_write: ModelSquareUnitPrice | null
  cache_write_1h?: ModelSquareUnitPrice | null
  input_multiplier?: number | null
  output_multiplier?: number | null
  cache_write_multiplier?: number | null
  cache_read_multiplier?: number | null
  per_request: ModelSquareUnitPrice | null
}

export interface ModelSquarePrices {
  input: ModelSquareUnitPrice | null
  output: ModelSquareUnitPrice | null
  cache_read: ModelSquareUnitPrice | null
  cache_write_5m: ModelSquareUnitPrice | null
  cache_write_1h: ModelSquareUnitPrice | null
  image_output?: ModelSquareUnitPrice | null
  per_request?: ModelSquareUnitPrice | null
  per_second?: ModelSquareUnitPrice | null
}

export interface ModelSquareModel {
  name: string
  billing_mode: ModelSquareBillingMode
  pricing_source?: 'system' | 'channel' | 'mixed'
  prices: ModelSquarePrices
  fast_prices: ModelSquareFastPrices | null
  tiers: ModelSquareTierPrice[]
  time_pricing?: {
    timezone: string
    weekdays_only?: boolean
    periods: { start_minute: number; end_minute: number; multiplier: number }[]
  } | null
  reasoning_effort_multipliers?: Partial<Record<'low' | 'medium' | 'high' | 'xhigh' | 'max', number>> | null
  reasoning_effort_multiplier_sources?: Partial<Record<'low' | 'medium' | 'high' | 'xhigh' | 'max', 'group' | 'channel'>> | null
}

export interface ModelSquareGroup {
  id: number
  name: string
  platform: string
  subscription_type: string
  default_multiplier: string
  effective_multiplier: string
  has_custom_multiplier: boolean
  video_rate_independent: boolean
  video_rate_multiplier: number
  model_count: number
}

export interface ModelSquareGroupsResult {
  groups: ModelSquareGroup[]
  catalog_updated_at: string
}

export interface ModelSquareModelsResult {
  group_id: number
  group_name: string
  effective_multiplier: string
  items: ModelSquareModel[]
  next_cursor: string | null
  catalog_updated_at: string
}

export interface ModelSquareModelsQuery {
  q?: string
  cursor?: string
  page_size?: number
  catalog_updated_at?: string
  signal?: AbortSignal
}

export async function listModelSquareGroups(signal?: AbortSignal): Promise<ModelSquareGroupsResult> {
  const { data } = await apiClient.get<ModelSquareGroupsResult>('/model-square/groups', { signal })
  return data
}

export async function listModelSquareModels(
  groupId: number,
  query: ModelSquareModelsQuery = {},
): Promise<ModelSquareModelsResult> {
  const { signal, ...params } = query
  const { data } = await apiClient.get<ModelSquareModelsResult>(`/model-square/groups/${groupId}/models`, {
    params,
    signal,
  })
  return data
}

export const modelSquareAPI = {
  listGroups: listModelSquareGroups,
  listModels: listModelSquareModels,
}

export default modelSquareAPI
