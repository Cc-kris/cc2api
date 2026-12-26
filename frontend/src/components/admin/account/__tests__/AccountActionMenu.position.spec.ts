import { nextTick } from 'vue'
import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountActionMenu from '../AccountActionMenu.vue'
import type { Account } from '@/types'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const account = { id: 1, type: 'apikey', platform: 'anthropic', status: 'active' } as Account
const rect = (partial: Partial<DOMRect>) =>
  ({ top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0, x: 0, y: 0, toJSON: () => ({}) , ...partial }) as DOMRect

describe('AccountActionMenu positioning', () => {
  it('flips above the anchor and stays inside the viewport near the bottom and right edges', async () => {
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 400 })
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 300 })
    window.dispatchEvent(new Event('resize'))

    const wrapper = mount(AccountActionMenu, {
      props: { show: true, account, anchorRect: rect({ top: 280, bottom: 296, left: 360, right: 392, width: 32, height: 16 }) },
      attachTo: document.body,
    })
    await nextTick()
    await nextTick()

    const menu = document.body.querySelector('.action-menu-content') as HTMLElement
    expect(menu).not.toBeNull()
    const top = parseFloat(menu.style.top)
    const left = parseFloat(menu.style.left)
    const height = menu.getBoundingClientRect().height
    const width = menu.getBoundingClientRect().width

    expect(top + height).toBeLessThanOrEqual(300)
    expect(top).toBeLessThan(280)
    expect(left + width).toBeLessThanOrEqual(400)
    expect(left).toBeGreaterThanOrEqual(0)
    wrapper.unmount()
  })
})
