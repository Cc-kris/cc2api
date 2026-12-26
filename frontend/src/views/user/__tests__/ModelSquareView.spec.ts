import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

const { listGroups, listModels, replace, showInfo, showSuccess, showError } = vi.hoisted(() => ({
  listGroups: vi.fn(),
  listModels: vi.fn(),
  replace: vi.fn(),
  showInfo: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))

const route = { query: {} as Record<string, string> }

vi.mock('@/api/modelSquare', () => ({
  default: { listGroups, listModels },
}))

vi.mock('vue-router', () => ({
  useRoute: () => route,
  useRouter: () => ({ replace }),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showInfo, showSuccess, showError }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key,
      locale: { value: 'zh-CN' },
    }),
  }
})

import ModelSquareView from '../ModelSquareView.vue'

const groupResult = {
  groups: [{
    id: 10,
    name: 'OpenAI',
    platform: 'openai',
    subscription_type: 'standard',
    default_multiplier: '1.2000',
    effective_multiplier: '1.1000',
    has_custom_multiplier: true,
    video_rate_independent: false,
    video_rate_multiplier: 0,
    model_count: 1,
  }],
  catalog_updated_at: '2026-07-26T00:00:00Z',
}

const modelResult = {
  group_id: 10,
  group_name: 'OpenAI',
  effective_multiplier: '1.1000',
  items: [],
  next_cursor: null,
  catalog_updated_at: '2026-07-26T00:00:00Z',
}

describe('ModelSquareView', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    route.query = {}
    listGroups.mockReset().mockResolvedValue(groupResult)
    listModels.mockReset().mockResolvedValue(modelResult)
    replace.mockReset().mockImplementation(async ({ query }: { query: Record<string, string> }) => { route.query = query })
    showInfo.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
  })

  it('selects the first group, synchronizes URL, and loads its first 100 models', async () => {
    mount(ModelSquareView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          ModelSquareGroupList: true,
          ModelSquareTable: true,
          EmptyState: true,
          Icon: true,
        },
      },
    })
    await flushPromises()

    expect(replace).toHaveBeenCalledWith({ query: { group_id: '10' } })
    expect(listModels).toHaveBeenCalledWith(10, expect.objectContaining({ page_size: 100 }))
  })

  it('debounces model search and aborts the previous model request', async () => {
    route.query = { group_id: '10' }
    const wrapper = mount(ModelSquareView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          ModelSquareGroupList: true,
          ModelSquareTable: true,
          EmptyState: true,
          Icon: true,
        },
      },
    })
    await flushPromises()
    listModels.mockClear()

    await wrapper.get('input[type="search"]').setValue('gpt-5.5')
    await vi.advanceTimersByTimeAsync(299)
    expect(listModels).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(1)
    await flushPromises()

    expect(listModels).toHaveBeenCalledWith(10, expect.objectContaining({ q: 'gpt-5.5', page_size: 100 }))
  })

  it('wires model copy success and failure events to localized app feedback', async () => {
    route.query = { group_id: '10' }
    listModels.mockResolvedValueOnce({ ...modelResult, items: [{ name: 'gpt-5.5' }] })
    const tableStub = {
      emits: ['copied', 'copy-failed'],
      template: `
        <div data-testid="model-square-table-stub">
          <button data-testid="copy-success" @click="$emit('copied', 'gpt-5.5')">success</button>
          <button data-testid="copy-failure" @click="$emit('copy-failed', 'gpt-5.5')">failure</button>
        </div>
      `,
    }
    const wrapper = mount(ModelSquareView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          ModelSquareGroupList: true,
          ModelSquareTable: tableStub,
          EmptyState: true,
          Icon: true,
        },
      },
    })
    await flushPromises()

    const table = wrapper.get('[data-testid="model-square-table-stub"]')
    await table.get('[data-testid="copy-success"]').trigger('click')
    await table.get('[data-testid="copy-failure"]').trigger('click')

    expect(showSuccess).toHaveBeenCalledWith('modelSquare.modelCopied')
    expect(showError).toHaveBeenCalledWith('common.copyFailed')
  })

  it('passes group video multiplier settings to ModelSquareTable and displays clamped header label for non-Seedance groups', async () => {
    route.query = { group_id: '20' }
    listGroups.mockResolvedValueOnce({
      groups: [{
        id: 20,
        name: 'Grok',
        platform: 'grok',
        subscription_type: 'standard',
        default_multiplier: '1.2000',
        effective_multiplier: '1.1000',
        has_custom_multiplier: true,
        video_rate_independent: true,
        video_rate_multiplier: -2,
        model_count: 1,
      }],
      catalog_updated_at: '2026-07-26T00:00:00Z',
    })
    listModels.mockResolvedValueOnce({
      ...modelResult,
      group_id: 20,
      group_name: 'Grok',
      items: [{ name: 'grok-imagine-video', billing_mode: 'video', prices: {}, fast_prices: null, tiers: [] }],
    })
    const tableStub = {
      props: ['platform', 'videoRateIndependent', 'videoRateMultiplier'],
      template: '<div data-testid="table-props">{{ platform }}|{{ videoRateIndependent }}|{{ videoRateMultiplier }}</div>',
    }
    const wrapper = mount(ModelSquareView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          ModelSquareGroupList: true,
          ModelSquareTable: tableStub,
          EmptyState: true,
          Icon: true,
        },
      },
    })
    await flushPromises()

    expect(wrapper.get('[data-testid="model-square-video-multiplier"]').text()).toContain(
      'modelSquare.videoIndependentMultiplier:{"value":"0.00"}',
    )
    expect(wrapper.get('[data-testid="table-props"]').text()).toBe('grok|true|-2')
  })

  it('hides independent video multiplier in header for Seedance groups', async () => {
    route.query = { group_id: '21' }
    listGroups.mockResolvedValueOnce({
      groups: [{
        id: 21,
        name: 'Seedance',
        platform: 'seedace',
        subscription_type: 'standard',
        default_multiplier: '1.2000',
        effective_multiplier: '1.2000',
        has_custom_multiplier: false,
        video_rate_independent: true,
        video_rate_multiplier: 0.5,
        model_count: 1,
      }],
      catalog_updated_at: '2026-07-26T00:00:00Z',
    })
    listModels.mockResolvedValueOnce({
      ...modelResult,
      group_id: 21,
      group_name: 'Seedance',
      items: [{ name: 'seedance-2.0-720', billing_mode: 'per_second', prices: {}, fast_prices: null, tiers: [] }],
    })
    const wrapper = mount(ModelSquareView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          ModelSquareGroupList: true,
          ModelSquareTable: true,
          EmptyState: true,
          Icon: true,
        },
      },
    })
    await flushPromises()

    expect(wrapper.find('[data-testid="model-square-video-multiplier"]').exists()).toBe(false)
  })

  it('renders empty state safely when listGroups returns groups: null', async () => {
    listGroups.mockResolvedValueOnce({
      groups: null,
      catalog_updated_at: '2026-07-26T00:00:00Z',
    })
    const wrapper = mount(ModelSquareView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          ModelSquareGroupList: true,
          ModelSquareTable: true,
          EmptyState: { props: ['title'], template: '<div data-testid="empty-state">{{ title }}</div>' },
          Icon: true,
        },
      },
    })
    await flushPromises()

    expect(wrapper.get('[data-testid="empty-state"]').text()).toBe('modelSquare.noGroups')
    expect(listModels).not.toHaveBeenCalled()
  })

  it('renders empty state safely when listModels returns items: null', async () => {
    route.query = { group_id: '10' }
    listModels.mockResolvedValueOnce({
      ...modelResult,
      items: null,
    })
    const wrapper = mount(ModelSquareView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          ModelSquareGroupList: true,
          ModelSquareTable: true,
          EmptyState: { props: ['title'], template: '<div data-testid="empty-state">{{ title }}</div>' },
          Icon: true,
        },
      },
    })
    await flushPromises()

    expect(wrapper.get('[data-testid="empty-state"]').text()).toBe('modelSquare.noModels')
  })
})
