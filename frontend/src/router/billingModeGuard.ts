import type { PublicSettings } from '@/types'

export interface BillingModePublicSettingsStore {
  publicSettingsLoaded: boolean
  cachedPublicSettings: PublicSettings | null
  fetchPublicSettings: () => Promise<PublicSettings | null>
}

/**
 * Resolve whether subscription routes are allowed (V10-R16 / V10-T55-FE / R54).
 *
 * Fail-open ONLY when public settings could not be loaded (network / load error).
 * When settings are loaded and `subscription_enabled === false`, ALWAYS returns false.
 */
export async function resolveSubscriptionEnabled(
  store: BillingModePublicSettingsStore,
): Promise<boolean> {
  if (!store.publicSettingsLoaded) {
    try {
      await store.fetchPublicSettings()
    } catch {
      return true
    }
  }

  const settings = store.cachedPublicSettings
  if (!settings) {
    // Public settings failed to load — fail open so transient failures do not lock out users.
    return true
  }

  if (typeof settings.subscription_enabled === 'boolean') {
    return settings.subscription_enabled
  }
  return true
}

/**
 * Resolve whether the site allows balance recharge (default true when unset).
 */
export function resolveBalanceEnabled(settings: PublicSettings | null | undefined): boolean {
  if (!settings) return true
  return settings.payment_balance_disabled !== true
}

export type SiteBillingMode = 'both' | 'recharge_only' | 'subscription_only' | 'none'

export function resolveSiteBillingMode(settings: PublicSettings | null | undefined): SiteBillingMode {
  const subEnabled = settings?.subscription_enabled !== false
  const balanceEnabled = settings?.payment_balance_disabled !== true
  if (subEnabled && balanceEnabled) return 'both'
  if (balanceEnabled) return 'recharge_only'
  if (subEnabled) return 'subscription_only'
  return 'none'
}
