// 分时高峰倍率（V09-R07 / AC17）的展示计算。
// 后端 service/group.go 的 PeakMultiplierAt 是唯一判定方：启用且本地时间
// 落在 [start, end) 时按 peak_rate_multiplier 计费。这里只负责展示文案，
// 任何计费判断都必须以后端为准。

/** 分组上可选的峰值倍率字段（AdminGroup / Group 都满足）。 */
export interface PeakRateFields {
  peak_rate_enabled?: boolean
  peak_start?: string
  peak_end?: string
  peak_rate_multiplier?: number
}

export interface PeakRateWindow {
  /** 高峰开始，HH:MM。 */
  start: string
  /** 高峰结束，HH:MM（不含）。 */
  end: string
  multiplier: number
}

const HHMM = /^([01]\d|2[0-3]):([0-5]\d)$/

function normalizeHHMM(value: string | undefined): string {
  const trimmed = (value ?? '').trim()
  return HHMM.test(trimmed) ? trimmed : ''
}

/**
 * 返回可展示的高峰窗口；未启用、时段非法、或倍率 <= 1 时返回 null。
 * 倍率 1 等价于没有优惠，不再占用界面空间。
 */
export function peakRateWindow(group: PeakRateFields | null | undefined): PeakRateWindow | null {
  if (!group || !group.peak_rate_enabled) return null
  const start = normalizeHHMM(group.peak_start)
  const end = normalizeHHMM(group.peak_end)
  const multiplier = group.peak_rate_multiplier
  if (!start || !end || start === end) return null
  if (multiplier === undefined || multiplier === null || !Number.isFinite(multiplier) || multiplier <= 1) {
    return null
  }
  return { start, end, multiplier }
}

/** 倍率去掉多余的尾随零：1.5 -> "1.5"，2 -> "2"。 */
export function formatPeakMultiplier(multiplier: number): string {
  if (!Number.isFinite(multiplier)) return ''
  return String(Number(multiplier.toFixed(4)))
}

/**
 * 当前是否处于高峰时段（本地时间，与后端一致）。
 * onlyUsedForDisplay：选号与计费都以服务端时间为准，这里只用于提示文案。
 */
export function isWithinPeakWindow(window: PeakRateWindow | null, now: Date = new Date()): boolean {
  if (!window) return false
  const minutes = now.getHours() * 60 + now.getMinutes()
  const start = toMinutes(window.start)
  const end = toMinutes(window.end)
  if (start < 0 || end < 0 || start === end) return false
  // 跨零点窗口后端已按非法配置拒绝，这里保持单段实现，不做隐式跨日展开。
  return start < end && minutes >= start && minutes < end
}

function toMinutes(hhmm: string): number {
  const [h, m] = hhmm.split(':')
  return Number(h) * 60 + Number(m)
}