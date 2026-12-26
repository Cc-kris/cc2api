import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import GroupBadge from '../GroupBadge.vue'

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en: {
  groups: { subscription: 'Subscription' }, admin: { users: { daysRemaining: '{days} days' } }
} } })

describe('GroupBadge', () => {
  it.each([
    ['grok', 'standard', 'bg-zinc-100', 'dark:bg-zinc-800', 'bg-black/10', '2x'],
    ['grok', 'subscription', 'bg-zinc-200', 'dark:bg-zinc-700', 'bg-zinc-300/70', 'Subscription'],
    ['antigravity', 'standard', 'bg-fuchsia-50', 'dark:bg-fuchsia-900/20', 'bg-black/10', '2x'],
    ['antigravity', 'subscription', 'bg-purple-100', 'dark:bg-purple-900/30', 'bg-purple-200/60', 'Subscription'],
    ['openai', 'standard', 'bg-green-50', 'dark:bg-green-900/20', 'bg-black/10', '2x'],
    ['composite', 'standard', 'bg-cyan-100', 'dark:bg-cyan-900/30', 'bg-black/10', '2x'],
    ['composite', 'subscription', 'bg-cyan-100', 'dark:bg-cyan-900/30', 'dark:bg-cyan-900/40', 'Subscription']
  ] as const)('keeps the %s %s badge distinct and labeled', (platform, subscriptionType, badge, darkBadge, label, text) => {
    const wrapper = mount(GroupBadge, { props: { name: 'Example', platform, subscriptionType, rateMultiplier: 2 },
      global: { plugins: [i18n], stubs: { PlatformIcon: true } } })
    expect(wrapper.classes()).toEqual(expect.arrayContaining([badge, darkBadge]))
    expect(wrapper.get('span.font-semibold').classes()).toContain(label)
    expect(wrapper.text()).toContain('Example')
    expect(wrapper.text()).toContain(text)
  })

  it('wraps a long group name instead of truncating it when truncate is off', () => {
    const wrapper = mount(GroupBadge, { props: { name: 'A very long group name that should stay readable', truncate: false },
      global: { plugins: [i18n], stubs: { PlatformIcon: true } } })
    const name = wrapper.get('span.min-w-0')
    expect(name.classes()).toContain('whitespace-normal')
    expect(name.classes()).not.toContain('truncate')
  })

  it('keeps the urgent subscription label ahead of platform styling', () => {
    const wrapper = mount(GroupBadge, { props: { name: 'Example', platform: 'grok', subscriptionType: 'subscription', daysRemaining: 2 },
      global: { plugins: [i18n], stubs: { PlatformIcon: true } } })
    const label = wrapper.get('span.font-semibold')
    expect(label.classes()).toContain('bg-red-200/80')
    expect(label.text()).toBe('2 days')
  })
})
