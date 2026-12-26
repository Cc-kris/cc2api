import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/api/client', () => ({
  default: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() },
  apiClient: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() }
}))

import { applyOAuthCredentials, accountsAPI } from '@/api/admin/accounts'

describe('applyOAuthCredentials API', () => {
  beforeEach(() => {
    post.mockReset()
  })

  it('posts credentials and optional extra to /admin/accounts/:id/apply-oauth-credentials', async () => {
    const account = {
      id: 42,
      name: 'openai-oauth',
      platform: 'openai',
      type: 'oauth',
      status: 'active',
      plan_type: 'team'
    }
    post.mockResolvedValueOnce({ data: account })

    const payload = {
      credentials: {
        access_token: 'synthetic-access',
        refresh_token: 'synthetic-refresh',
        expires_at: 1800000000
      },
      extra: { email: 'user@example.com' }
    }

    const result = await applyOAuthCredentials(42, payload)

    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith('/admin/accounts/42/apply-oauth-credentials', payload)
    expect(result).toEqual(account)
    expect(accountsAPI.applyOAuthCredentials).toBe(applyOAuthCredentials)
  })

  it('propagates 409 and 503 backend errors unchanged', async () => {
    post.mockRejectedValueOnce({
      status: 409,
      code: 409,
      reason: 'OAUTH_CREDENTIALS_CHANGED',
      message: 'account changed during authorization'
    })
    await expect(
      applyOAuthCredentials(42, { credentials: { access_token: 'synthetic-access' } })
    ).rejects.toMatchObject({ status: 409, reason: 'OAUTH_CREDENTIALS_CHANGED' })

    post.mockRejectedValueOnce({
      status: 503,
      code: 503,
      reason: 'OAUTH_CACHE_INVALIDATION_FAILED',
      message: 'cache invalidation failed'
    })
    await expect(
      applyOAuthCredentials(42, { credentials: { access_token: 'synthetic-access' } })
    ).rejects.toMatchObject({ status: 503, reason: 'OAUTH_CACHE_INVALIDATION_FAILED' })
  })
})
