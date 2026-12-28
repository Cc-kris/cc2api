/**
 * Shared formatting helpers for channel monitor views (admin + user).
 *
 * Centralises:
 *  - status / provider label + badge class lookups
 *  - latency / availability / percent number formatting
 *  - dashboard-style helpers (HSL for availability, provider gradient, relative time)
 *
 * i18n keys live under `monitorCommon.*` so admin and user views share the
 * same translation source.
 */

import { useI18n } from 'vue-i18n'
import type {
  MonitorHealthWindow,
  MonitorMode,
  MonitorStatus,
  Provider,
} from '@/api/admin/channelMonitor'
import {
  PROVIDER_OPENAI,
  PROVIDER_ANTHROPIC,
  PROVIDER_GEMINI,
  PROVIDER_GROK,
  PROVIDER_ANTIGRAVITY,
  PROVIDER_KIMI,
  PROVIDER_ZHIPU,
  PROVIDER_DEEPSEEK,
  PROVIDER_MINIMAX,
  PROVIDER_OPENCODE_GO,
  STATUS_OPERATIONAL,
  STATUS_DEGRADED,
  STATUS_FAILED,
  STATUS_ERROR,
} from '@/constants/channelMonitor'

const NEUTRAL_BADGE = 'bg-gray-100 text-gray-800 dark:bg-dark-700 dark:text-gray-300'

/** Availability HSL hue multiplier: 0%=red(0) / 50%=yellow(60) / 100%=green(120). */
const HSL_HUE_PER_PERCENT = 1.2
const HSL_SATURATION = 72
const HSL_LIGHTNESS = 42

export const HEALTH_WINDOW_EMPTY = '—'

export interface AvailabilityRow {
  primary_status: MonitorStatus | ''
  availability_7d: number | null | undefined
  health_windows?: MonitorHealthWindow[] | null
}

export interface HealthWindowResolution {
  /** True when resolved from a matching health_windows entry. */
  fromHealthWindow: boolean
  /** True when known with a finite numeric availability_pct (0 is valid). */
  isKnown: boolean
  /** Numeric percentage (0..100) when known/legacy, null when unknown/unavailable. */
  availabilityPct: number | null
  /** Display string: formatted percentage (e.g. "0.00%", "97.50%") or "—" when unknown. */
  text: string
  /** Sample hint for unknown health windows (e.g. "Insufficient samples (3/10)"). */
  sampleHint: string | null
  /** Matched window entry when present. */
  window?: MonitorHealthWindow
}

export function findHealthWindow(
  healthWindows: MonitorHealthWindow[] | null | undefined,
  days: number,
): MonitorHealthWindow | undefined {
  if (!Array.isArray(healthWindows)) return undefined
  return healthWindows.find((w) => w && w.days === days)
}

export function useChannelMonitorFormat() {
  const { t } = useI18n()

  function modeLabel(mode: MonitorMode = 'active'): string {
    return t(`monitorCommon.mode.${mode}`)
  }

  function modeBadgeClass(mode: MonitorMode): string {
    switch (mode) {
      case 'quota':
        return 'bg-blue-100 text-blue-700 dark:bg-blue-500/15 dark:text-blue-300'
      case 'passive':
        return 'bg-violet-100 text-violet-700 dark:bg-violet-500/15 dark:text-violet-300'
      default:
        return NEUTRAL_BADGE
    }
  }

  function modelLabel(model: string): string {
    return model === 'quota' ? t('channelStatus.quota.modelLabel') : model
  }

  function statusLabel(s: MonitorStatus | ''): string {
    if (!s) return t('monitorCommon.status.unknown')
    return t(`monitorCommon.status.${s}`)
  }

  function statusBadgeClass(s: MonitorStatus | ''): string {
    switch (s) {
      case STATUS_OPERATIONAL:
        return 'bg-emerald-100 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
      case STATUS_DEGRADED:
        return 'bg-amber-100 text-amber-700 dark:bg-amber-500/15 dark:text-amber-300'
      case STATUS_FAILED:
        return 'bg-red-100 text-red-700 dark:bg-red-500/15 dark:text-red-300'
      case STATUS_ERROR:
      default:
        return NEUTRAL_BADGE
    }
  }

  function providerLabel(p: Provider | string): string {
    if (
      p === PROVIDER_OPENAI ||
      p === PROVIDER_ANTHROPIC ||
      p === PROVIDER_GEMINI ||
      p === PROVIDER_GROK ||
      p === PROVIDER_ANTIGRAVITY ||
      p === PROVIDER_KIMI ||
      p === PROVIDER_ZHIPU ||
      p === PROVIDER_DEEPSEEK ||
      p === PROVIDER_MINIMAX ||
      p === PROVIDER_OPENCODE_GO
    ) {
      return t(`monitorCommon.providers.${p}`)
    }
    return p || '-'
  }

  function providerBadgeClass(p: Provider | string): string {
    switch (p) {
      case PROVIDER_OPENAI:
        return 'bg-emerald-100 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300'
      case PROVIDER_ANTHROPIC:
        return 'bg-orange-100 text-orange-700 dark:bg-orange-500/15 dark:text-orange-300'
      case PROVIDER_GEMINI:
        return 'bg-sky-100 text-sky-700 dark:bg-sky-500/15 dark:text-sky-300'
      case PROVIDER_GROK:
        return 'bg-zinc-100 text-zinc-700 dark:bg-zinc-500/15 dark:text-zinc-300'
      case PROVIDER_MINIMAX:
        return 'bg-rose-100 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300'
      case PROVIDER_OPENCODE_GO:
        return 'bg-pink-100 text-pink-700 dark:bg-pink-500/15 dark:text-pink-300'
      default:
        return NEUTRAL_BADGE
    }
  }

  /**
   * Tailwind class for a provider radio-button-style picker (active/inactive state).
   * Reuses the same emerald/orange/sky palette as providerBadgeClass to keep
   * visual semantics consistent across badges and pickers.
   */
  function providerPickerClass(p: Provider | string, active: boolean): string {
    switch (p) {
      case PROVIDER_OPENAI:
        return active
          ? 'border-emerald-500 bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300 dark:border-emerald-400'
          : 'border-gray-200 bg-white text-gray-600 hover:border-emerald-300 hover:text-emerald-700 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-400 dark:hover:border-emerald-500/50'
      case PROVIDER_ANTHROPIC:
        return active
          ? 'border-orange-500 bg-orange-50 text-orange-700 dark:bg-orange-500/15 dark:text-orange-300 dark:border-orange-400'
          : 'border-gray-200 bg-white text-gray-600 hover:border-orange-300 hover:text-orange-700 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-400 dark:hover:border-orange-500/50'
      case PROVIDER_GEMINI:
        return active
          ? 'border-sky-500 bg-sky-50 text-sky-700 dark:bg-sky-500/15 dark:text-sky-300 dark:border-sky-400'
          : 'border-gray-200 bg-white text-gray-600 hover:border-sky-300 hover:text-sky-700 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-400 dark:hover:border-sky-500/50'
      case PROVIDER_GROK:
        return active
          ? 'border-zinc-500 bg-zinc-50 text-zinc-800 dark:bg-zinc-500/15 dark:text-zinc-200 dark:border-zinc-400'
          : 'border-gray-200 bg-white text-gray-600 hover:border-zinc-400 hover:text-zinc-800 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-400 dark:hover:border-zinc-500/50'
      case PROVIDER_MINIMAX:
        return active
          ? 'border-rose-500 bg-rose-50 text-rose-700 dark:bg-rose-500/15 dark:text-rose-300 dark:border-rose-400'
          : 'border-gray-200 bg-white text-gray-600 hover:border-rose-300 hover:text-rose-700 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-400 dark:hover:border-rose-500/50'
      case PROVIDER_OPENCODE_GO:
        return active
          ? 'border-pink-500 bg-pink-50 text-pink-700 dark:bg-pink-500/15 dark:text-pink-300 dark:border-pink-400'
          : 'border-gray-200 bg-white text-gray-600 hover:border-pink-300 hover:text-pink-700 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-400 dark:hover:border-pink-500/50'
      default:
        return active
          ? 'border-gray-400 bg-gray-50 text-gray-700 dark:border-dark-500 dark:bg-dark-700 dark:text-gray-200'
          : 'border-gray-200 bg-white text-gray-600 hover:border-gray-300 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-400'
    }
  }

  function formatLatency(ms: number | null | undefined): string {
    if (ms == null) return t('monitorCommon.latencyEmpty')
    return String(Math.round(ms))
  }

  function formatPercent(v: number | null | undefined): string {
    if (v == null || Number.isNaN(v)) return '-'
    return `${v.toFixed(2)}%`
  }

  function resolveHealthWindow(
    healthWindows: MonitorHealthWindow[] | null | undefined,
    days: number,
    fallbackPct?: number | null,
  ): HealthWindowResolution {
    const matched = findHealthWindow(healthWindows, days)
    if (matched) {
      const hasValidPct =
        matched.status === 'known' &&
        typeof matched.availability_pct === 'number' &&
        Number.isFinite(matched.availability_pct)
      if (hasValidPct) {
        return {
          fromHealthWindow: true,
          isKnown: true,
          availabilityPct: matched.availability_pct,
          text: formatPercent(matched.availability_pct),
          sampleHint: null,
          window: matched,
        }
      }
      const hasCounts =
        typeof matched.sample_count === 'number' &&
        Number.isFinite(matched.sample_count) &&
        typeof matched.minimum_sample === 'number' &&
        Number.isFinite(matched.minimum_sample)
      const sampleHint = hasCounts
        ? matched.sample_count < matched.minimum_sample
          ? t('monitorCommon.insufficientSamples', {
              count: matched.sample_count,
              min: matched.minimum_sample,
            })
          : t('monitorCommon.healthWindowUnknownWithCount', {
              count: matched.sample_count,
              min: matched.minimum_sample,
            })
        : t('monitorCommon.healthWindowUnknown')
      return {
        fromHealthWindow: true,
        isKnown: false,
        availabilityPct: null,
        text: HEALTH_WINDOW_EMPTY,
        sampleHint,
        window: matched,
      }
    }

    if (typeof fallbackPct === 'number' && Number.isFinite(fallbackPct)) {
      return {
        fromHealthWindow: false,
        isKnown: true,
        availabilityPct: fallbackPct,
        text: formatPercent(fallbackPct),
        sampleHint: null,
      }
    }
    return {
      fromHealthWindow: false,
      isKnown: false,
      availabilityPct: null,
      text: '-',
      sampleHint: null,
    }
  }

  function resolveAvailability(row: AvailabilityRow, days = 7): HealthWindowResolution {
    if (findHealthWindow(row.health_windows, days)) {
      return resolveHealthWindow(row.health_windows, days, row.availability_7d)
    }
    if (!row.primary_status) {
      return {
        fromHealthWindow: false,
        isKnown: false,
        availabilityPct: null,
        text: '-',
        sampleHint: null,
      }
    }
    return resolveHealthWindow(undefined, days, row.availability_7d)
  }

  function formatAvailability(row: AvailabilityRow): string {
    return resolveAvailability(row, 7).text
  }

  function formatRelativeTime(iso: string | null | undefined): string {
    if (!iso) return t('monitorCommon.latencyEmpty')
    const ts = Date.parse(iso)
    if (Number.isNaN(ts)) return t('monitorCommon.latencyEmpty')
    const diffSec = Math.max(0, Math.floor((Date.now() - ts) / 1000))
    if (diffSec < 60) return t('monitorCommon.relativeSecondsAgo', { n: diffSec })
    const diffMin = Math.floor(diffSec / 60)
    if (diffMin < 60) return t('monitorCommon.relativeMinutesAgo', { n: diffMin })
    const diffHour = Math.floor(diffMin / 60)
    if (diffHour < 24) return t('monitorCommon.relativeHoursAgo', { n: diffHour })
    const diffDay = Math.floor(diffHour / 24)
    return t('monitorCommon.relativeDaysAgo', { n: diffDay })
  }

  return {
    modeLabel,
    modeBadgeClass,
    modelLabel,
    statusLabel,
    statusBadgeClass,
    providerLabel,
    providerBadgeClass,
    providerPickerClass,
    formatLatency,
    formatPercent,
    resolveHealthWindow,
    resolveAvailability,
    formatAvailability,
    formatRelativeTime,
  }
}

/**
 * Map availability percent to an HSL colour (red -> yellow -> green).
 * Returns undefined for null/NaN so callers can fall back to a neutral colour.
 */
export function hslForPct(pct: number | null | undefined): string | undefined {
  if (pct === null || pct === undefined || Number.isNaN(pct)) return undefined
  const clamped = Math.max(0, Math.min(100, pct))
  const hue = clamped * HSL_HUE_PER_PERCENT
  return `hsl(${hue} ${HSL_SATURATION}% ${HSL_LIGHTNESS}%)`
}

/**
 * Tailwind gradient class for the provider icon tile background.
 */
export function providerGradient(provider: string): string {
  switch (provider) {
    case PROVIDER_OPENAI:
      return 'bg-gradient-to-br from-emerald-50 to-emerald-100 dark:from-emerald-500/10 dark:to-emerald-500/20'
    case PROVIDER_ANTHROPIC:
      return 'bg-gradient-to-br from-orange-50 to-amber-100 dark:from-orange-500/10 dark:to-amber-500/20'
    case PROVIDER_GEMINI:
      return 'bg-gradient-to-br from-sky-50 to-indigo-100 dark:from-sky-500/10 dark:to-indigo-500/20'
    case PROVIDER_GROK:
      return 'bg-gradient-to-br from-zinc-50 to-neutral-200 dark:from-zinc-500/10 dark:to-neutral-500/20'
    case PROVIDER_MINIMAX:
      return 'bg-gradient-to-br from-rose-50 to-rose-100 dark:from-rose-500/10 dark:to-rose-500/20'
    case PROVIDER_OPENCODE_GO:
      return 'bg-gradient-to-br from-pink-50 to-pink-100 dark:from-pink-500/10 dark:to-pink-500/20'
    default:
      return 'bg-gradient-to-br from-gray-100 to-gray-200 dark:from-dark-700 dark:to-dark-600'
  }
}
