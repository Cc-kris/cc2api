import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/api/client', () => ({ default: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() }, apiClient: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() } }))

import { createOpenAICodexPAT } from '@/api/admin/accounts'
import type { OpenAICodexPATCreateRequest } from '@/types'

const syntheticToken = 'at-synthetic-test-token-0000'

describe('createOpenAICodexPAT API', () => {
  beforeEach(() => {
    post.mockReset()
  })

  it('posts the payload to the pinned create-from-codex-pat endpoint and returns the sanitized account', async () => {
    const account = { id: 7, name: 'pat', platform: 'openai', type: 'oauth', status: 'active' }
    post.mockResolvedValueOnce({ data: account })
    const payload: OpenAICodexPATCreateRequest = {
      access_token: syntheticToken,
      name: 'pat',
      notes: null,
      proxy_id: null,
      concurrency: 3,
      priority: 1,
      rate_multiplier: 1,
      group_ids: [2],
      auto_pause_on_expired: true,
      extra: { codex_cli_only: true }
    }

    const result = await createOpenAICodexPAT(payload)

    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith('/admin/openai/create-from-codex-pat', payload)
    expect(result).toEqual(account)
    expect(result).not.toHaveProperty('access_token')
  })

  it('propagates backend errors to the caller without swallowing them', async () => {
    post.mockRejectedValueOnce({ status: 400, code: 400, reason: '', error: undefined, message: 'validation failed', metadata: {} })
    await expect(createOpenAICodexPAT({ access_token: syntheticToken })).rejects.toMatchObject({ status: 400 })
  })
})
