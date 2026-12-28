import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { useAppStore } from '@/stores/app'
import { FeatureFlags, isFeatureFlagEnabled } from '../featureFlags'

describe('FeatureFlags.mcp', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
  })

  it('defaults to hidden (opt-in) when public settings are unloaded or mcp_enabled is absent', () => {
    expect(isFeatureFlagEnabled(FeatureFlags.mcp)).toBe(false)

    const appStore = useAppStore()
    appStore.cachedPublicSettings = { mcp_enabled: false } as any
    expect(isFeatureFlagEnabled(FeatureFlags.mcp)).toBe(false)
  })

  it('returns true only when mcp_enabled is explicitly true', () => {
    const appStore = useAppStore()
    appStore.cachedPublicSettings = { mcp_enabled: true } as any
    expect(isFeatureFlagEnabled(FeatureFlags.mcp)).toBe(true)
  })
})
