import { beforeEach, describe, expect, it, vi } from 'vitest'

const { get, post, put, deleteRequest } = vi.hoisted(() => ({
  get: vi.fn(),
  post: vi.fn(),
  put: vi.fn(),
  deleteRequest: vi.fn()
}))

vi.mock('@/api/client', () => ({
  apiClient: { get, post, put, delete: deleteRequest }
}))

import {
  createCompositeRoute,
  deleteCompositeRoute,
  listCompositeRoutes,
  previewCompositeRoute,
  updateCompositeRoute
} from '@/api/admin/groups'
import type { CompositeModelRoute, CompositeRoutePreview } from '@/types'

const route: CompositeModelRoute = {
  id: 9,
  public_model: 'public-alias',
  match_type: 'prefix',
  target_platform: 'openai',
  upstream_model: 'gpt-5.4',
  endpoint: 'responses',
  priority: 20,
  enabled: true,
  notes: 'route note'
}

const apiError = (status: number) => ({
  status,
  code: `HTTP_${status}`,
  message: `HTTP ${status} response`
})

describe('admin composite route API client', () => {
  beforeEach(() => {
    get.mockReset()
    post.mockReset()
    put.mockReset()
    deleteRequest.mockReset()
  })

  it('calls GET and POST on the composite route endpoints', async () => {
    get.mockResolvedValueOnce({ data: [route] })
    post.mockResolvedValueOnce({ data: route })

    await expect(listCompositeRoutes(4)).resolves.toEqual([route])
    await expect(createCompositeRoute(4, { public_model: 'public-alias', target_platform: 'openai' })).resolves.toEqual(route)

    expect(get).toHaveBeenCalledWith('/admin/groups/4/composite-routes')
    expect(post).toHaveBeenCalledWith('/admin/groups/4/composite-routes', {
      public_model: 'public-alias',
      target_platform: 'openai'
    })
  })

  it('serializes only explicitly supplied PUT fields, including false and zero', async () => {
    put.mockResolvedValue({ data: route })
    const partial = {
      enabled: false,
      priority: 0,
      notes: undefined
    }

    await expect(updateCompositeRoute(4, 9, partial)).resolves.toEqual(route)

    expect(put).toHaveBeenCalledWith('/admin/groups/4/composite-routes/9', {
      enabled: false,
      priority: 0
    })
  })

  it('calls DELETE and returns its actual response contract', async () => {
    deleteRequest.mockResolvedValue({ data: { id: 9, deleted: true } })

    await expect(deleteCompositeRoute(4, 9)).resolves.toEqual({ id: 9, deleted: true })
    expect(deleteRequest).toHaveBeenCalledWith('/admin/groups/4/composite-routes/9')
  })

  it('preserves preview hit data and safely represents a null rule on no match', async () => {
    const detectorHit: CompositeRoutePreview = {
      matched: true,
      rule: null,
      target_platform: 'openai',
      upstream_model: 'gpt-5.4',
      source: 'detector'
    }
    const noMatch: CompositeRoutePreview = {
      matched: false,
      rule: null,
      target_platform: null,
      upstream_model: null,
      source: 'none'
    }
    post.mockResolvedValueOnce({ data: detectorHit }).mockResolvedValueOnce({ data: noMatch })

    await expect(previewCompositeRoute(4, { model: 'gpt-5.4', endpoint: 'responses' })).resolves.toEqual(detectorHit)
    await expect(previewCompositeRoute(4, { model: 'unknown-model' })).resolves.toEqual(noMatch)

    expect(post).toHaveBeenNthCalledWith(1, '/admin/groups/4/composite-routes/preview', {
      model: 'gpt-5.4',
      endpoint: 'responses'
    })
    expect(post).toHaveBeenNthCalledWith(2, '/admin/groups/4/composite-routes/preview', {
      model: 'unknown-model'
    })
  })

  it('preserves ambiguity and ordered candidate platforms in the preview response', async () => {
    const preview: CompositeRoutePreview = {
      matched: false,
      rule: null,
      target_platform: null,
      upstream_model: null,
      source: 'ambiguity',
      ambiguous: true,
      candidate_platforms: ['kimi', 'openai']
    }
    post.mockResolvedValueOnce({ data: preview })

    await expect(previewCompositeRoute(4, { model: 'shared-model' })).resolves.toEqual(preview)
  })

  it.each([400, 403, 404, 409])('passes the backend %i error through unchanged', async status => {
    const error = apiError(status)
    post.mockRejectedValue(error)

    await expect(createCompositeRoute(4, { public_model: 'alias', target_platform: 'openai' })).rejects.toBe(error)
  })
})
