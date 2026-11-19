import { describe, expect, it, vi } from 'vitest'

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn()
  })
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    antigravity: {
      generateAuthUrl: vi.fn(),
      exchangeCode: vi.fn(),
      refreshAntigravityToken: vi.fn()
    }
  }
}))

import { useAntigravityOAuth } from '@/composables/useAntigravityOAuth'
import type { AntigravityTokenInfo } from '@/api/admin/antigravity'

describe('Antigravity manual refresh-token fallback', () => {
  const exchangeResult = { access_token: 'synthetic-access', expires_at: 1_900_000_000 }
  const manualToken = 'synthetic-manual'

  it.each([
    { name: 'omitted', response: exchangeResult },
    { name: 'empty', response: { ...exchangeResult, refresh_token: '' } },
    { name: 'whitespace-only', response: { ...exchangeResult, refresh_token: '   ' } }
  ])('retains the supplied manual token when the replacement is $name', ({ response }) => {
    const credentials = useAntigravityOAuth().buildCredentials(response, manualToken)
    expect(credentials).toMatchObject({
      access_token: 'synthetic-access', refresh_token: manualToken, expires_at: '1900000000'
    })
  })

  it('prefers the returned refresh token over the supplied manual token', () => {
    const response: AntigravityTokenInfo = { ...exchangeResult, refresh_token: 'synthetic-rotated' }
    const credentials = useAntigravityOAuth().buildCredentials(response, manualToken)
    expect(credentials.refresh_token).toBe('synthetic-rotated')
  })

  it('omits the refresh token from serialized credentials when neither source provides one', () => {
    const credentials = useAntigravityOAuth().buildCredentials(exchangeResult)
    expect(JSON.parse(JSON.stringify(credentials))).not.toHaveProperty('refresh_token')
  })
})

// This builder is shared by OAuth creation, refresh-token import and reauthorization.
describe('Antigravity subscription metadata', () => {
  it.each(['pro', 'ultra', 'free'])('preserves the upstream %s plan when saving credentials', (plan) => {
    const oauth = useAntigravityOAuth()
    const credentials = oauth.buildCredentials({ plan_type: plan } as never)
    expect(credentials.plan_type).toBe(plan)
  })

  it('does not invent a plan when subscription discovery is unavailable', () => {
    const credentials = useAntigravityOAuth().buildCredentials({} as never)
    expect(credentials).not.toHaveProperty('plan_type')
  })
})
