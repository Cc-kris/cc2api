import { nextTick } from 'vue'
import { mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import TablePageLayout from '../TablePageLayout.vue'

afterEach(() => {
  window.innerWidth = 1024
})

describe('TablePageLayout mobile table scrolling', () => {
  it('keeps desktop DataTable markup in a wrapper at tablet width', async () => {
    window.innerWidth = 768
    const wrapper = mount(TablePageLayout, {
      slots: {
        table: '<div class="table-wrapper" data-testid="table-wrapper"><table><tbody><tr><td>wide</td></tr></tbody></table></div>',
      },
    })
    await nextTick()

    expect(wrapper.classes()).toContain('mobile-mode')
    expect(wrapper.get('[data-testid="table-wrapper"]').element.parentElement?.classList.contains('table-scroll-container')).toBe(true)
    expect(wrapper.get('table').exists()).toBe(true)
  })

  it('keeps the mobile card layout at the narrow viewport breakpoint', async () => {
    window.innerWidth = 375
    const wrapper = mount(TablePageLayout, {
      slots: {
        table: '<div data-testid="mobile-cards">cards</div>',
      },
    })
    await nextTick()

    expect(wrapper.classes()).toContain('mobile-mode')
    expect(wrapper.get('[data-testid="mobile-cards"]').exists()).toBe(true)
  })
})
