import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import RechargeBonusTierEditor from '../RechargeBonusTierEditor.vue'
import type { RechargeBonusMode, RechargeBonusTier } from '@/types/payment'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) =>
      params ? `${key}:${JSON.stringify(params)}` : key,
  }),
}))

enableAutoUnmount(afterEach)

function mountEditor(props: { mode?: RechargeBonusMode; tiers?: RechargeBonusTier[]; notice?: string } = {}) {
  return mount(RechargeBonusTierEditor, {
    props: {
      mode: props.mode ?? 'bonus',
      tiers: props.tiers ?? [],
      notice: props.notice ?? '',
    },
  })
}

describe('RechargeBonusTierEditor', () => {
  it('switches mode between bonus and discount', async () => {
    const wrapper = mountEditor({ mode: 'bonus' })
    await wrapper.get('[data-testid="bonus-mode-discount"]').trigger('click')
    expect(wrapper.emitted('update:mode')?.[0]).toEqual(['discount'])
  })

  it('adds, sorts, and removes tiers', async () => {
    const wrapper = mountEditor({
      mode: 'bonus',
      tiers: [
        { min_amount: 500, bonus_percent: 20 },
        { min_amount: 100, bonus_percent: 10 },
      ],
    })

    await wrapper.get('[data-testid="sort-tiers-btn"]').trigger('click')
    expect(wrapper.emitted('update:tiers')?.[0]).toEqual([
      [
        { min_amount: 100, bonus_percent: 10 },
        { min_amount: 500, bonus_percent: 20 },
      ],
    ])

    await wrapper.get('[data-testid="add-tier-btn"]').trigger('click')
    expect(wrapper.emitted('update:tiers')?.[1]).toEqual([
      [
        { min_amount: 500, bonus_percent: 20 },
        { min_amount: 100, bonus_percent: 10 },
        { min_amount: 600, bonus_percent: 10 },
      ],
    ])

    await wrapper.get('[data-testid="remove-tier-0"]').trigger('click')
    expect(wrapper.emitted('update:tiers')?.[2]).toEqual([
      [{ min_amount: 100, bonus_percent: 10 }],
    ])
  })

  it('allows >=100% in bonus mode but rejects >=100% in discount mode', async () => {
    const bonusWrapper = mountEditor({
      mode: 'bonus',
      tiers: [{ min_amount: 100, bonus_percent: 100 }],
    })
    expect(bonusWrapper.find('[data-testid="bonus-validation-error"]').exists()).toBe(false)

    const discountWrapper = mountEditor({
      mode: 'discount',
      tiers: [{ min_amount: 100, bonus_percent: 100 }],
    })
    expect(discountWrapper.get('[data-testid="bonus-validation-error"]').text()).toContain(
      'admin.settings.payment.bonusTierDiscountTooHigh',
    )
    expect(discountWrapper.emitted('validation-change')?.[0]).toEqual([
      'admin.settings.payment.bonusTierDiscountTooHigh',
    ])
  })

  it('rejects duplicate thresholds and emits notice updates', async () => {
    const wrapper = mountEditor({
      mode: 'bonus',
      tiers: [
        { min_amount: 100, bonus_percent: 10 },
        { min_amount: 100, bonus_percent: 15 },
      ],
    })
    expect(wrapper.get('[data-testid="bonus-validation-error"]').text()).toContain(
      'admin.settings.payment.bonusTierDuplicate',
    )

    await wrapper.get('[data-testid="bonus-notice-input"]').setValue('Promo **active**')
    expect(wrapper.emitted('update:notice')?.[0]).toEqual(['Promo **active**'])
  })
})
