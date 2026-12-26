import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import ModelSquareGroupList from '../ModelSquareGroupList.vue'
import type { ModelSquareGroup } from '@/api/modelSquare'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key,
  }),
}))

function makeGroup(overrides: Partial<ModelSquareGroup> = {}): ModelSquareGroup {
  return {
    id: 1,
    name: 'Grok Group',
    platform: 'grok',
    subscription_type: 'standard',
    default_multiplier: '1.2000',
    effective_multiplier: '1.1000',
    has_custom_multiplier: true,
    video_rate_independent: false,
    video_rate_multiplier: 0,
    model_count: 3,
    ...overrides,
  }
}

describe('ModelSquareGroupList', () => {
  it('shows independent video multiplier for normal, zero, and clamped negative values on non-Seedance groups', () => {
    const groups: ModelSquareGroup[] = [
      makeGroup({ id: 1, name: 'Grok 0.5x', video_rate_independent: true, video_rate_multiplier: 0.5 }),
      makeGroup({ id: 2, name: 'Grok Free', video_rate_independent: true, video_rate_multiplier: 0 }),
      makeGroup({ id: 3, name: 'Grok Negative', video_rate_independent: true, video_rate_multiplier: -2 }),
    ]
    const wrapper = mount(ModelSquareGroupList, {
      props: { groups, selectedId: 1 },
      global: { stubs: { Icon: true, SearchInput: true, Teleport: true } },
    })

    const labels = wrapper.findAll('[data-testid="model-square-group-video-multiplier"]')
    expect(labels).toHaveLength(3)
    expect(labels[0].text()).toContain('modelSquare.videoIndependentMultiplier:{"value":"0.50"}')
    expect(labels[1].text()).toContain('modelSquare.videoIndependentMultiplier:{"value":"0.00"}')
    expect(labels[2].text()).toContain('modelSquare.videoIndependentMultiplier:{"value":"0.00"}')
  })

  it('hides independent video multiplier when disabled or on Seedance platform', () => {
    const groups: ModelSquareGroup[] = [
      makeGroup({ id: 1, name: 'Grok Off', video_rate_independent: false, video_rate_multiplier: 0.5 }),
      makeGroup({ id: 2, name: 'Seedance', platform: 'seedace', video_rate_independent: true, video_rate_multiplier: 0.5 }),
    ]
    const wrapper = mount(ModelSquareGroupList, {
      props: { groups, selectedId: 1 },
      global: { stubs: { Icon: true, SearchInput: true, Teleport: true } },
    })

    expect(wrapper.findAll('[data-testid="model-square-group-video-multiplier"]')).toHaveLength(0)
  })
})
