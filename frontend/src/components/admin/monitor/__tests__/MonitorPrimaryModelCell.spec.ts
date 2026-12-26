import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { createI18n } from 'vue-i18n'
import { expect, it } from 'vitest'
import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import MonitorPrimaryModelCell from '../MonitorPrimaryModelCell.vue'

it('localizes only the visible quota selector and preserves the canonical model value', async () => {
  const i18n = createI18n({ legacy: false, locale: 'en', messages: { en, 'zh-CN': zh } })
  const row = Object.freeze({ primary_model: 'quota', primary_status: 'operational', mode: 'quota' }) as ChannelMonitor
  const wrapper = mount(MonitorPrimaryModelCell, {
    props: { row },
    global: {
      plugins: [i18n],
      stubs: { HelpTooltip: { template: '<div><slot name="trigger"/><div data-testid="tooltip"><slot/></div></div>' } },
    },
  })
  const label = () => wrapper.get(':scope > span:first-child').text()
  const tooltip = wrapper.get('[data-testid="tooltip"]')
  expect(label()).toBe('Quota')
  expect(tooltip.text()).toContain('Quota')
  i18n.global.locale.value = 'zh-CN'
  await nextTick()
  expect(label()).toBe('配额')
  expect(tooltip.text()).toContain('配额')
  expect(row.primary_model).toBe('quota')
  expect(wrapper.props('row').primary_model).toBe('quota')
  await wrapper.setProps({ row: { ...row, primary_model: 'grok-4', mode: 'active' } })
  expect(label()).toBe('grok-4')
  expect(tooltip.text()).toContain('grok-4')
  wrapper.unmount()
})
