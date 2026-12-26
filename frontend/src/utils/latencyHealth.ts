import type { UsageLog } from '@/types'

const OUTPUT_RATE_REQUEST_TYPES = new Set(['sync', 'stream', 'ws_v2', 'cyber'])

export type UsageOutputRateInput = {
  output_tokens?: number | null
  duration_ms?: number | null
  image_count?: number | null
  image_output_tokens?: number | null
  billing_mode?: UsageLog['billing_mode']
  request_type?: string | null
}

/**
 * 计算并格式化单次请求的输出 TPS（输出 token ÷ 完整请求耗时，含首字等待）。
 * 图片计费、Live/未知请求类型或缺少有效输出/耗时时返回 '—'。
 */
export const formatUsageOutputRate = (row: UsageOutputRateInput): string => {
  const outputTokens = row.output_tokens
  const durationMs = row.duration_ms
  if (
    (row.image_count ?? 0) > 0 ||
    (row.image_output_tokens ?? 0) > 0 ||
    row.billing_mode === 'image' ||
    (row.request_type && !OUTPUT_RATE_REQUEST_TYPES.has(row.request_type)) ||
    outputTokens == null ||
    !Number.isFinite(outputTokens) ||
    outputTokens <= 0 ||
    durationMs == null ||
    !Number.isFinite(durationMs) ||
    durationMs <= 0
  ) {
    return '—'
  }
  return `${((outputTokens * 1000) / durationMs).toFixed(1)} tok/s`
}
