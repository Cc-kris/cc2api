import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { vi } from 'vitest'
import PlatformTypeBadge from '../PlatformTypeBadge.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (k: string) => k })
}))

describe('PlatformTypeBadge Agent Platform (Vertex) rename', () => {
  it('renders Agent Platform (Vertex) for Gemini service_account without batchImage text', () => {
    const wrapper = mount(PlatformTypeBadge, {
      props: { platform: 'gemini', type: 'service_account' },
      global: { stubs: { PlatformIcon: true, Icon: true, GrokFreeIcon: true } }
    })
    expect(wrapper.text()).toContain('Agent Platform (Vertex)')
    expect(wrapper.text().toLowerCase()).not.toContain('batchimage')
  })

  it('keeps Vertex label for Anthropic service_account', () => {
    const wrapper = mount(PlatformTypeBadge, {
      props: { platform: 'anthropic', type: 'service_account' },
      global: { stubs: { PlatformIcon: true, Icon: true, GrokFreeIcon: true } }
    })
    expect(wrapper.text()).toContain('Vertex')
    expect(wrapper.text()).not.toContain('Agent Platform (Vertex)')
  })
})
