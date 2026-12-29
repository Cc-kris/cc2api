import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => {
        if (!params) return key
        return Object.entries(params).reduce(
          (acc, [k, v]) => acc.replace(`{${k}}`, String(v)),
          key,
        )
      },
      locale: { value: 'zh-CN' },
    }),
  }
})

import AmountInput from '../AmountInput.vue'

describe('AmountInput', () => {
  it('shows bonus badge and credited total per tier in bonus mode', () => {
    const wrapper = mount(AmountInput, {
      props: {
        modelValue: 100,
        amounts: [50, 100, 500],
        currency: 'CNY',
        multiplier: 1,
        bonusMode: 'bonus',
        bonusTiers: [
          { min_amount: 100, bonus_percent: 10 },
          { min_amount: 500, bonus_percent: 20 },
        ],
      },
    })

    expect(wrapper.text()).toContain('payment.bonus.bonusBadge')
    expect(wrapper.text()).toContain('payment.bonus.creditedTotal')
  })

  it('shows discount badge and discounted subtotal per tier in discount mode', () => {
    const wrapper = mount(AmountInput, {
      props: {
        modelValue: 100,
        amounts: [50, 100, 500],
        currency: 'CNY',
        multiplier: 1,
        bonusMode: 'discount',
        bonusTiers: [{ min_amount: 100, bonus_percent: 20 }],
      },
    })

    expect(wrapper.text()).toContain('payment.bonus.discountBadge')
    expect(wrapper.text()).toContain('payment.bonus.payAfterDiscount')
  })

  it('hides custom amount input by default (allowCustom defaults to false)', () => {
    const wrapper = mount(AmountInput, {
      props: {
        modelValue: 10,
        currency: 'CNY',
      },
    })

    expect(wrapper.find('#payment-custom-amount').exists()).toBe(false)
    expect(wrapper.text()).toContain('payment.quickAmounts')
  })

  it('hides quick amount heading and grid when quick amounts are empty and allowCustom is true', () => {
    const wrapper = mount(AmountInput, {
      props: {
        modelValue: null,
        amounts: [],
        allowCustom: true,
        currency: 'CNY',
      },
    })

    expect(wrapper.text()).not.toContain('payment.quickAmounts')
    expect(wrapper.find('[data-testid="no-available-quick-amounts"]').exists()).toBe(false)
    expect(wrapper.find('#payment-custom-amount').exists()).toBe(true)
  })

  it('shows unavailable prompt when no quick amounts match limits and allowCustom is false', () => {
    const wrapper = mount(AmountInput, {
      props: {
        modelValue: null,
        amounts: [10, 50],
        min: 100,
        max: 500,
        allowCustom: false,
        currency: 'CNY',
      },
    })

    expect(wrapper.text()).not.toContain('payment.quickAmounts')
    expect(wrapper.find('[data-testid="no-available-quick-amounts"]').text()).toBe(
      'payment.noAvailableQuickAmounts',
    )
    expect(wrapper.find('#payment-custom-amount').exists()).toBe(false)
  })

  it('rolls back DOM input value immediately when invalid input is rejected (V10-T47)', async () => {
    const wrapper = mount(AmountInput, {
      props: {
        modelValue: 10,
        currency: 'CNY',
        allowCustom: true,
      },
    })

    const input = wrapper.get('#payment-custom-amount')
    const el = input.element as HTMLInputElement
    expect(el.value).toBe('10')

    for (const invalid of ['10abc', '10.555', '-10', '1e2']) {
      el.value = invalid
      await input.trigger('input')
      expect(el.value).toBe('10')
      expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    }
  })

  it('accepts valid intermediate decimal input like "10." and emits on valid number', async () => {
    const wrapper = mount(AmountInput, {
      props: {
        modelValue: 10,
        currency: 'CNY',
        allowCustom: true,
      },
    })

    const input = wrapper.get('#payment-custom-amount')
    const el = input.element as HTMLInputElement

    el.value = '10.'
    await input.trigger('input')
    expect(el.value).toBe('10.')
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()

    el.value = '10.5'
    await input.trigger('input')
    expect(el.value).toBe('10.5')
    expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([10.5])
  })
})
