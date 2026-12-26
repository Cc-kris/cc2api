import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { batchRefresh } from '../accounts'

describe('admin accounts batchRefresh API', () => {
  beforeEach(() => {
    vi.spyOn(apiClient, 'post').mockResolvedValue({
      data: {
        total: 2,
        success: 1,
        failed: 1,
        success_ids: [10],
        failed_ids: [20],
        errors: [{ account_id: 20, error: 'refresh failed' }],
        warnings: null
      }
    } as any)
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('sends Idempotency-Key header when provided', async () => {
    const result = await batchRefresh([10, 20], { idempotencyKey: '  idem-key-123  ' })

    expect(apiClient.post).toHaveBeenCalledWith(
      '/admin/accounts/batch-refresh',
      { account_ids: [10, 20] },
      expect.objectContaining({
        timeout: 120000,
        headers: { 'Idempotency-Key': 'idem-key-123' }
      })
    )
    expect(result.success_ids).toEqual([10])
    expect(result.failed_ids).toEqual([20])
  })

  it('omits headers when idempotencyKey is not provided or blank', async () => {
    await batchRefresh([10])
    const [, , config] = vi.mocked(apiClient.post).mock.calls[0]
    expect(config).toEqual({ timeout: 120000 })

    await batchRefresh([10], { idempotencyKey: '   ' })
    const [, , config2] = vi.mocked(apiClient.post).mock.calls[1]
    expect(config2).toEqual({ timeout: 120000 })
  })
})
