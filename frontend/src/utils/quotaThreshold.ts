export function parseQuotaThresholdExtra(raw: unknown): number | null {
  if (typeof raw === 'number') {
    return Number.isFinite(raw) ? raw : null
  }
  if (typeof raw === 'string') {
    const trimmed = raw.trim()
    if (!trimmed) return null
    const num = Number(trimmed)
    return Number.isFinite(num) ? num : null
  }
  return null
}

export function parseQuotaDisabledExtra(raw: unknown): boolean {
  if (raw === true) return true
  if (typeof raw === 'number') return raw === 1
  if (typeof raw === 'string') {
    const normalized = raw.trim().toLowerCase()
    return normalized === 'true' || normalized === '1'
  }
  return false
}

/**
 * 将百分比 (0~100) 精确转换为后端十进制阈值 (0~1)。
 * 空值返回 null；非有限或越界返回 NaN。
 * 采用 Math.round(num * 10) / 1000 消除 0..100 步长 0.1 的 IEEE-754 浮点尾差。
 */
export function percentToQuotaThreshold(raw: number | string | null | undefined): number | null {
  if (raw === null || raw === undefined) return null
  if (typeof raw === 'string' && raw.trim() === '') return null
  const num = Number(typeof raw === 'string' ? raw.trim() : raw)
  if (!Number.isFinite(num) || num < 0 || num > 100) return Number.NaN
  const ratio = Math.round(num * 10) / 1000
  return ratio === 0 ? 0 : ratio
}

/**
 * 将后端十进制阈值 (0~1) 转换为 UI 百分比 (0~100)。
 */
export function quotaThresholdToPercent(
  value: number | string | null | undefined,
  options?: { positiveOnly?: boolean }
): number | null {
  const num = parseQuotaThresholdExtra(value)
  if (num === null) return null
  if (options?.positiveOnly && num <= 0) return null
  const percent = Math.round(num * 1000) / 10
  return percent === 0 ? 0 : percent
}
