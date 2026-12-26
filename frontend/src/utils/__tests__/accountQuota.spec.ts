import { describe, expect, it } from 'vitest'
import { supportsAccountQuota } from '@/utils/accountQuota'

describe('supportsAccountQuota', () => {
  it.each(['apikey', 'bedrock', 'service_account'] as const)('enables quota for %s accounts', (type) => {
    expect(supportsAccountQuota(type)).toBe(true)
  })

  it.each(['oauth', 'setup-token', 'upstream'] as const)('disables quota for %s accounts', (type) => {
    expect(supportsAccountQuota(type)).toBe(false)
  })

  it('disables quota when the account type is missing', () => {
    expect(supportsAccountQuota(undefined)).toBe(false)
    expect(supportsAccountQuota(null)).toBe(false)
  })
})
