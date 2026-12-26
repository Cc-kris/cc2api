/**
 * Redeem code API endpoints
 * Handles redeem code redemption for users
 */

import { apiClient } from './client'
import type { PaginatedResponse, RedeemCodeRequest } from '@/types'

export interface RedeemHistoryItem {
  id: number
  code: string
  type: string
  value: number
  status: string
  used_at: string
  created_at: string
  // Notes from admin for admin_balance/admin_concurrency types
  notes?: string
  // Subscription-specific fields
  group_id?: number
  validity_days?: number
  group?: {
    id: number
    name: string
  }
}

/**
 * Redeem a code
 * @param code - Redeem code string
 * @returns Redemption result with updated balance or concurrency
 */
export async function redeem(code: string): Promise<{
  message: string
  type: string
  value: number
  new_balance?: number
  new_concurrency?: number
}> {
  const payload: RedeemCodeRequest = { code }

  const { data } = await apiClient.post<{
    message: string
    type: string
    value: number
    new_balance?: number
    new_concurrency?: number
  }>('/redeem', payload)

  return data
}

/**
 * Get user's redemption history (legacy array when no pagination params are passed,
 * paginated response when page/pageSize are provided).
 */
export async function getHistory(): Promise<RedeemHistoryItem[]>
export async function getHistory(
  page: number,
  pageSize: number
): Promise<PaginatedResponse<RedeemHistoryItem>>
export async function getHistory(
  page?: number,
  pageSize?: number
): Promise<RedeemHistoryItem[] | PaginatedResponse<RedeemHistoryItem>> {
  if (page !== undefined || pageSize !== undefined) {
    const { data } = await apiClient.get<PaginatedResponse<RedeemHistoryItem>>('/redeem/history', {
      params: { page: page ?? 1, page_size: pageSize ?? 20 }
    })
    return data
  }
  const { data } = await apiClient.get<RedeemHistoryItem[]>('/redeem/history')
  return data
}

export const redeemAPI = {
  redeem,
  getHistory
}

export default redeemAPI
