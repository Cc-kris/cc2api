import type { VideoModelPrices } from '@/types'

export const videoPriceResolutions = ['480p', '720p', '1080p'] as const
export type VideoPriceResolution = typeof videoPriceResolutions[number]
export type VideoModelPriceDraft = Record<string, Record<VideoPriceResolution, string>>

const knownFamilies = ['grok-imagine-video', 'grok-imagine-video-1.5']

export function videoModelPricesToDraft(prices?: VideoModelPrices): VideoModelPriceDraft {
  const stored = Object.entries(prices ?? {})
  const families = [...new Set([...knownFamilies, ...stored.map(([family]) => family).sort()])]
  const byFamily = new Map(stored)
  return Object.fromEntries(families.map((family) => {
    const tiers = byFamily.get(family)
    return [family, Object.fromEntries(videoPriceResolutions.map((tier) => [tier, String(tiers?.[tier] ?? '')]))]
  })) as VideoModelPriceDraft
}

export function parseVideoModelPrice(raw: string): number | null | undefined {
  const value = raw.trim().replace(',', '.')
  if (!value) return null
  // String(number) may use exponent notation for legitimate stored prices.
  if (!/^(?:\d+(?:\.\d*)?|\.\d+)(?:e[+-]?\d+)?$/i.test(value)) return undefined
  const amount = Number(value)
  const mantissa = value.split(/e/i, 1)[0]
  if (!Number.isFinite(amount) || (amount === 0 && /[1-9]/.test(mantissa))) return undefined
  return amount
}

export function videoModelPricePayload(draft: VideoModelPriceDraft): VideoModelPrices {
  const output: VideoModelPrices = Object.create(null)
  for (const [family, values] of Object.entries(draft)) {
    const tiers: NonNullable<VideoModelPrices[string]> = {}
    for (const tier of videoPriceResolutions) {
      const amount = parseVideoModelPrice(values[tier])
      if (typeof amount === 'number') tiers[tier] = amount
    }
    if (Object.keys(tiers).length) output[family] = tiers
  }
  return output
}
