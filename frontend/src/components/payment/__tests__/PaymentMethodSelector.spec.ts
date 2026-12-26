import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, fallback?: string) => fallback || key,
    }),
  }
})

import PaymentMethodSelector from '../PaymentMethodSelector.vue'

describe('PaymentMethodSelector', () => {
  it('uses exact 4-brand icons and selected styles only for built-in types', () => {
    const wrapper = mount(PaymentMethodSelector, {
      props: {
        selected: 'alipay_custom',
        methods: [
          { type: 'alipay', fee_rate: 0, available: true },
          { type: 'wxpay', fee_rate: 0, available: true },
          { type: 'alipay_custom', display_name: 'Alipay Custom Channel', fee_rate: 1.5, available: true },
          { type: 'wxpay2', display_name: 'My Custom Wx', fee_rate: 0, available: true },
        ],
      },
    })

    const buttons = wrapper.findAll('button')
    expect(buttons).toHaveLength(4)

    // Built-in alipay and wxpay render <img> icons
    expect(buttons[0].find('img').exists()).toBe(true)
    expect(buttons[1].find('img').exists()).toBe(true)

    // Custom methods containing 'alipay' or 'wxpay' substrings MUST NOT use brand icons or brand selected class
    const customAlipayBtn = buttons.find(b => b.text().includes('Alipay Custom Channel'))!
    expect(customAlipayBtn.find('img').exists()).toBe(false)
    expect(customAlipayBtn.find('svg').exists()).toBe(true)
    expect(customAlipayBtn.classes()).toContain('border-primary-500')
    expect(customAlipayBtn.classes()).not.toContain('border-[#02A9F1]')

    const customWxBtn = buttons.find(b => b.text().includes('My Custom Wx'))!
    expect(customWxBtn.find('img').exists()).toBe(false)
  })

  it('uses display_name and sets title tooltip with min-w-0 for long names', () => {
    const longName = 'Super Long Custom EasyPay Payment Method Name That Might Truncate'
    const wrapper = mount(PaymentMethodSelector, {
      props: {
        selected: 'usdt_trc20',
        methods: [
          { type: 'usdt_trc20', display_name: longName, fee_rate: 2, available: true },
        ],
      },
    })

    const btn = wrapper.get('button')
    expect(btn.attributes('title')).toBe(longName)
    expect(btn.classes()).toContain('min-w-0')
    expect(btn.text()).toContain(longName)
    expect(btn.find('.truncate').attributes('title')).toBe(longName)
  })

  it('emits select only for available methods', async () => {
    const wrapper = mount(PaymentMethodSelector, {
      props: {
        selected: 'alipay',
        methods: [
          { type: 'alipay', fee_rate: 0, available: true },
          { type: 'wxpay', fee_rate: 0, available: false },
        ],
      },
    })

    const buttons = wrapper.findAll('button')
    await buttons[1].trigger('click')
    expect(wrapper.emitted('select')).toBeUndefined()

    await buttons[0].trigger('click')
    expect(wrapper.emitted('select')).toEqual([['alipay']])
  })
})
