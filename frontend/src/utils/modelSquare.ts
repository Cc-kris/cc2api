import type { ModelSquareBillingMode } from '@/api/modelSquare'

export const MODEL_SQUARE_SEEDANCE_PLATFORM = 'seedace'

export function isVideoBillingMode(mode: ModelSquareBillingMode | string | undefined): boolean {
  return mode === 'video' || mode === 'per_second'
}

export function normalizeVideoRateMultiplier(value: number | null | undefined): number {
  if (typeof value !== 'number' || !Number.isFinite(value) || value < 0) return 0
  return value
}

/**
 * Matches backend modelSquareEffectivePriceMultiplier:
 * - Seedance local relay ignores independent video rate and uses group rate.
 * - Other platforms use max(0, video_rate_multiplier) when video_rate_independent is enabled.
 * - Returns null when the independent video multiplier does not apply or the runtime multiplier is missing/non-finite.
 */
export function resolveIndependentVideoMultiplier(
  platform: string | undefined,
  videoRateIndependent: boolean | undefined,
  videoRateMultiplier: number | undefined,
): number | null {
  if (!videoRateIndependent || platform === MODEL_SQUARE_SEEDANCE_PLATFORM) return null
  if (typeof videoRateMultiplier !== 'number' || !Number.isFinite(videoRateMultiplier)) return null
  return videoRateMultiplier <= 0 ? 0 : videoRateMultiplier
}
