import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent } from 'vue'
import type {
  ModelSquareGroup,
  ModelSquareGroupsResult,
  ModelSquareModel,
  ModelSquareModelsResult,
} from '@/api/modelSquare'

const { listGroups, listModels } = vi.hoisted(() => ({
  listGroups: vi.fn(),
  listModels: vi.fn(),
}))

vi.mock('@/api/modelSquare', () => ({
  default: { listGroups, listModels },
}))

import { useModelSquare } from '../useModelSquare'

function makeGroup(overrides: Partial<ModelSquareGroup> = {}): ModelSquareGroup {
  return {
    id: 1,
    name: 'OpenAI',
    platform: 'openai',
    subscription_type: 'standard',
    default_multiplier: '1.0000',
    effective_multiplier: '1.0000',
    has_custom_multiplier: false,
    video_rate_independent: false,
    video_rate_multiplier: 0,
    model_count: 1,
    ...overrides,
  }
}

function makeModel(name: string): ModelSquareModel {
  return {
    name,
    billing_mode: 'token',
    prices: {
      input: null,
      output: null,
      cache_read: null,
      cache_write_5m: null,
      cache_write_1h: null,
    },
    fast_prices: null,
    tiers: [],
  }
}

describe('useModelSquare', () => {
  let wrappers: VueWrapper[] = []

  function setup() {
    let composable!: ReturnType<typeof useModelSquare>
    const Host = defineComponent({
      setup() {
        composable = useModelSquare()
        return () => null
      },
    })
    wrappers.push(mount(Host))
    return composable
  }

  beforeEach(() => {
    listGroups.mockReset()
    listModels.mockReset()
  })

  afterEach(() => {
    for (const wrapper of wrappers) wrapper.unmount()
    wrappers = []
  })

  describe('loadGroups', () => {
    it('keeps non-empty groups and catalog_updated_at intact', async () => {
      const group = makeGroup({ id: 10, name: 'OpenAI' })
      listGroups.mockResolvedValueOnce({
        groups: [group],
        catalog_updated_at: '2026-12-25T00:00:00Z',
      } satisfies ModelSquareGroupsResult)

      const state = setup()
      const result = await state.loadGroups()

      expect(state.groups.value).toEqual([group])
      expect(result.groups).toEqual([group])
      expect(state.catalogUpdatedAt.value).toBe('2026-12-25T00:00:00Z')
    })

    it('keeps empty groups array as []', async () => {
      listGroups.mockResolvedValueOnce({
        groups: [],
        catalog_updated_at: '2026-12-25T00:00:00Z',
      } satisfies ModelSquareGroupsResult)

      const state = setup()
      const result = await state.loadGroups()

      expect(state.groups.value).toEqual([])
      expect(result.groups).toEqual([])
    })

    it('normalizes groups: null to [] without throwing TypeError', async () => {
      listGroups.mockResolvedValueOnce({
        groups: null,
        catalog_updated_at: '2026-12-25T00:00:00Z',
      } as unknown as ModelSquareGroupsResult)

      const state = setup()
      const result = await state.loadGroups()

      expect(state.groups.value).toEqual([])
      expect(result.groups).toEqual([])
      expect(result.groups.some((group) => group.id === 1)).toBe(false)
      expect(state.groupsError.value).toBeNull()
    })

    it('normalizes non-array groups or null result to []', async () => {
      listGroups.mockResolvedValueOnce({
        groups: { bad: true },
        catalog_updated_at: '2026-12-25T00:00:00Z',
      } as unknown as ModelSquareGroupsResult)

      const state = setup()
      const nonArrayResult = await state.loadGroups()
      expect(state.groups.value).toEqual([])
      expect(nonArrayResult.groups).toEqual([])

      listGroups.mockResolvedValueOnce(null as unknown as ModelSquareGroupsResult)
      const nullResult = await state.loadGroups()
      expect(state.groups.value).toEqual([])
      expect(state.catalogUpdatedAt.value).toBeNull()
      expect(nullResult.groups).toEqual([])
    })
  })

  describe('loadModels', () => {
    it('loads non-empty models and appends next page items', async () => {
      const m1 = makeModel('gpt-5.5')
      const m2 = makeModel('gpt-5.6')
      listModels
        .mockResolvedValueOnce({
          group_id: 10,
          group_name: 'OpenAI',
          effective_multiplier: '1.0000',
          items: [m1],
          next_cursor: 'cursor-1',
          catalog_updated_at: '2026-12-25T00:00:00Z',
        } satisfies ModelSquareModelsResult)
        .mockResolvedValueOnce({
          group_id: 10,
          group_name: 'OpenAI',
          effective_multiplier: '1.0000',
          items: [m2],
          next_cursor: null,
          catalog_updated_at: '2026-12-25T00:00:00Z',
        } satisfies ModelSquareModelsResult)

      const state = setup()
      await state.loadModels(10, '', false)
      expect(state.items.value).toEqual([m1])
      expect(state.hasMore.value).toBe(true)

      await state.loadModels(10, '', true)
      expect(state.items.value).toEqual([m1, m2])
      expect(state.hasMore.value).toBe(false)
    })

    it('keeps empty items array as [] on initial load and append', async () => {
      const m1 = makeModel('gpt-5.5')
      listModels
        .mockResolvedValueOnce({
          group_id: 10,
          group_name: 'OpenAI',
          effective_multiplier: '1.0000',
          items: [],
          next_cursor: null,
          catalog_updated_at: '2026-12-25T00:00:00Z',
        } satisfies ModelSquareModelsResult)
        .mockResolvedValueOnce({
          group_id: 10,
          group_name: 'OpenAI',
          effective_multiplier: '1.0000',
          items: [m1],
          next_cursor: 'cursor-1',
          catalog_updated_at: '2026-12-25T00:00:00Z',
        } satisfies ModelSquareModelsResult)
        .mockResolvedValueOnce({
          group_id: 10,
          group_name: 'OpenAI',
          effective_multiplier: '1.0000',
          items: [],
          next_cursor: null,
          catalog_updated_at: '2026-12-25T00:00:00Z',
        } satisfies ModelSquareModelsResult)

      const state = setup()
      await state.loadModels(10, '', false)
      expect(state.items.value).toEqual([])

      await state.loadModels(10, '', false)
      await state.loadModels(10, '', true)
      expect(state.items.value).toEqual([m1])
    })

    it('normalizes items: null to [] on initial load without throwing TypeError', async () => {
      listModels.mockResolvedValueOnce({
        group_id: 10,
        group_name: 'OpenAI',
        effective_multiplier: '1.0000',
        items: null,
        next_cursor: null,
        catalog_updated_at: '2026-12-25T00:00:00Z',
      } as unknown as ModelSquareModelsResult)

      const state = setup()
      const result = await state.loadModels(10, '', false)

      expect(state.items.value).toEqual([])
      expect(state.items.value.length).toBe(0)
      expect(result?.items).toEqual([])
      expect(state.modelsError.value).toBeNull()
    })

    it('normalizes items: null to [] on append pagination without losing existing items', async () => {
      const m1 = makeModel('gpt-5.5')
      listModels
        .mockResolvedValueOnce({
          group_id: 10,
          group_name: 'OpenAI',
          effective_multiplier: '1.0000',
          items: [m1],
          next_cursor: 'cursor-1',
          catalog_updated_at: '2026-12-25T00:00:00Z',
        } satisfies ModelSquareModelsResult)
        .mockResolvedValueOnce({
          group_id: 10,
          group_name: 'OpenAI',
          effective_multiplier: '1.0000',
          items: null,
          next_cursor: null,
          catalog_updated_at: '2026-12-25T00:00:00Z',
        } as unknown as ModelSquareModelsResult)

      const state = setup()
      await state.loadModels(10, '', false)
      const result = await state.loadModels(10, '', true)

      expect(state.items.value).toEqual([m1])
      expect(result?.items).toEqual([])
      expect(state.nextCursor.value).toBeNull()
      expect(state.modelsError.value).toBeNull()
    })

    it('normalizes non-array items to [] on initial load', async () => {
      listModels.mockResolvedValueOnce({
        group_id: 10,
        group_name: 'OpenAI',
        effective_multiplier: '1.0000',
        items: { bad: true },
        next_cursor: null,
        catalog_updated_at: '2026-12-25T00:00:00Z',
      } as unknown as ModelSquareModelsResult)

      const state = setup()
      const result = await state.loadModels(10, '', false)

      expect(state.items.value).toEqual([])
      expect(result?.items).toEqual([])
    })
  })
})
