/**
 * formatScaled formats a per-token (or per-request) USD price scaled by `scale`.
 *
 *   formatScaled(0.000003, 1_000_000) → "$3"        // per 1M tokens
 *   formatScaled(0.5,        1)        → "$0.5"      // per request
 *   formatScaled(null,       1_000_000) → "-"
 *
 * Uses toPrecision(10) then strips trailing zeros to avoid IEEE 754 display noise.
 */
/** Explicit absolute prices (including zero) precede interval multipliers. */
export function effectiveIntervalPrice(price: number | null | undefined, base: number | null | undefined, multiplier?: number | null): number | null {
  if (price != null) return price
  if (base == null || multiplier == null) return null
  return base * multiplier
}

export function formatMinute(minute: number): string {
  return `${String(Math.floor(minute / 60)).padStart(2, '0')}:${String(minute % 60).padStart(2, '0')}`
}

export function formatScaled(value: number | null, scale: number, minFractionDigits = 0): string {
  if (value == null || !Number.isFinite(value) || !Number.isFinite(scale)) return '-'
  const scaled = value * scale
  if (!Number.isFinite(scaled)) return '-'
  const normalized = Object.is(scaled, -0) ? 0 : scaled
  let formatted = Number(normalized.toPrecision(10)).toString()
  if (!/[eE]/.test(formatted) && Number.isInteger(minFractionDigits) && minFractionDigits > 0) {
    const decimalIndex = formatted.indexOf('.')
    const fractionLength = decimalIndex === -1 ? 0 : formatted.length - decimalIndex - 1
    if (fractionLength < minFractionDigits) {
      formatted += `${decimalIndex === -1 ? '.' : ''}${'0'.repeat(minFractionDigits - fractionLength)}`
    }
  }
  return `$${formatted}`
}
