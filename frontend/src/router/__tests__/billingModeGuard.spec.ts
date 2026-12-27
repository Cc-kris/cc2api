import { describe, expect, it, vi } from 'vitest'
import { resolveSubscriptionEnabled, resolveSiteBillingMode, type BillingModePublicSettingsStore } from '../billingModeGuard'
import type { PublicSettings } from '@/types'

function makeSettings(overrides: Partial<PublicSettings> = {}): PublicSettings {
  return {
    subscription_enabled: true,
    payment_balance_disabled: false,
    ...overrides,
  } as PublicSettings
}

describe('billingModeGuard (V10-T16-FE / V10-T55-FE / R54)', () => {
  it('blocks subscription routes strictly when subscription_enabled === false is loaded', async () => {
    const store: BillingModePublicSettingsStore = {
      publicSettingsLoaded: true,
      cachedPublicSettings: makeSettings({ subscription_enabled: false }),
      fetchPublicSettings: vi.fn(),
    }

    await expect(resolveSubscriptionEnabled(store)).resolves.toBe(false)
    expect(store.fetchPublicSettings).not.toHaveBeenCalled()
  })

  it('waits for public settings and blocks when server returns subscription_enabled: false', async () => {
    const store: BillingModePublicSettingsStore = {
      publicSettingsLoaded: false,
      cachedPublicSettings: null,
      fetchPublicSettings: vi.fn(async () => {
        const s = makeSettings({ subscription_enabled: false })
        store.cachedPublicSettings = s
        store.publicSettingsLoaded = true
        return s
      }),
    }

    await expect(resolveSubscriptionEnabled(store)).resolves.toBe(false)
    expect(store.fetchPublicSettings).toHaveBeenCalledTimes(1)
  })

  it('fails open when public settings return null (load failure)', async () => {
    const store: BillingModePublicSettingsStore = {
      publicSettingsLoaded: false,
      cachedPublicSettings: null,
      fetchPublicSettings: vi.fn().mockResolvedValue(null),
    }

    await expect(resolveSubscriptionEnabled(store)).resolves.toBe(true)
  })

  it('fails open when fetching public settings throws a network error', async () => {
    const store: BillingModePublicSettingsStore = {
      publicSettingsLoaded: false,
      cachedPublicSettings: null,
      fetchPublicSettings: vi.fn().mockRejectedValue(new Error('network error')),
    }

    await expect(resolveSubscriptionEnabled(store)).resolves.toBe(true)
  })

  it('allows subscription routes when subscription_enabled is true or omitted', async () => {
    const storeTrue: BillingModePublicSettingsStore = {
      publicSettingsLoaded: true,
      cachedPublicSettings: makeSettings({ subscription_enabled: true }),
      fetchPublicSettings: vi.fn(),
    }
    const storeOmitted: BillingModePublicSettingsStore = {
      publicSettingsLoaded: true,
      cachedPublicSettings: { payment_enabled: true } as PublicSettings,
      fetchPublicSettings: vi.fn(),
    }

    await expect(resolveSubscriptionEnabled(storeTrue)).resolves.toBe(true)
    await expect(resolveSubscriptionEnabled(storeOmitted)).resolves.toBe(true)
  })

  it('resolves all 4 site billing modes accurately', () => {
    expect(resolveSiteBillingMode(makeSettings({ subscription_enabled: true, payment_balance_disabled: false }))).toBe('both')
    expect(resolveSiteBillingMode(makeSettings({ subscription_enabled: false, payment_balance_disabled: false }))).toBe('recharge_only')
    expect(resolveSiteBillingMode(makeSettings({ subscription_enabled: true, payment_balance_disabled: true }))).toBe('subscription_only')
    expect(resolveSiteBillingMode(makeSettings({ subscription_enabled: false, payment_balance_disabled: true }))).toBe('none')
  })
})
