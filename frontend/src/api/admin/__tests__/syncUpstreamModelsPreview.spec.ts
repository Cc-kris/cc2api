import { beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))

vi.mock('@/api/client', () => ({
  default: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() },
  apiClient: { post, get: vi.fn(), put: vi.fn(), delete: vi.fn() }
}))

import accountsAPI, {
  syncUpstreamModelsPreview,
  type SyncUpstreamModelsPreviewRequest
} from '@/api/admin/accounts'

describe('syncUpstreamModelsPreview API', () => {
  beforeEach(() => {
    post.mockReset()
  })

  it('posts exact preview payload to /admin/accounts/models/sync-upstream-preview and returns models', async () => {
    const payload: SyncUpstreamModelsPreviewRequest = {
      platform: 'openai',
      type: 'apikey',
      api_key: 'test-preview-key-placeholder',
      base_url: 'https://api.openai.com',
      proxy_id: 7,
      model_mapping: { 'gpt-custom': 'gpt-5.4' }
    }
    const response = { models: ['gpt-5.4', 'gpt-5-mini'] }
    post.mockResolvedValueOnce({ data: response })

    const result = await syncUpstreamModelsPreview(payload)

    expect(accountsAPI.syncUpstreamModelsPreview).toBe(syncUpstreamModelsPreview)
    expect(post).toHaveBeenCalledTimes(1)
    expect(post).toHaveBeenCalledWith(
      '/admin/accounts/models/sync-upstream-preview',
      payload,
      undefined
    )
    expect(result).toEqual(response)
  })

  it('forwards AbortSignal and preserves empty models array', async () => {
    const controller = new AbortController()
    const payload: SyncUpstreamModelsPreviewRequest = {
      platform: 'antigravity',
      type: 'apikey',
      api_key: 'test-preview-key-placeholder',
      base_url: 'https://gateway.example.com/antigravity'
    }
    post.mockResolvedValueOnce({ data: { models: [] } })

    const result = await syncUpstreamModelsPreview(payload, controller.signal)

    expect(post).toHaveBeenCalledWith(
      '/admin/accounts/models/sync-upstream-preview',
      payload,
      { signal: controller.signal }
    )
    expect(result).toEqual({ models: [] })
  })

  it('rejects cleanly with backend 400/403/502 error objects', async () => {
    const payload: SyncUpstreamModelsPreviewRequest = {
      platform: 'kimi',
      type: 'apikey',
      api_key: 'test-preview-key-placeholder'
    }
    post.mockRejectedValueOnce({ status: 400, reason: 'unsupported' })
    await expect(syncUpstreamModelsPreview(payload)).rejects.toMatchObject({
      status: 400,
      reason: 'unsupported'
    })

    post.mockRejectedValueOnce({ status: 403, code: 'FORBIDDEN' })
    await expect(syncUpstreamModelsPreview(payload)).rejects.toMatchObject({
      status: 403,
      code: 'FORBIDDEN'
    })

    post.mockRejectedValueOnce({ status: 502, reason: 'upstream' })
    await expect(syncUpstreamModelsPreview(payload)).rejects.toMatchObject({
      status: 502,
      reason: 'upstream'
    })
  })
})
