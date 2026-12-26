import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { createI18n } from 'vue-i18n'
import { useChannelMonitorFormat } from '../useChannelMonitorFormat'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import de from '@/i18n/locales/de'
import fr from '@/i18n/locales/fr'
import ru from '@/i18n/locales/ru'

const messages = { en, zh, de, fr, ru }
const modes = ['active', 'passive', 'quota'] as const

it.each([
  ['en', ['Active probe', 'Passive telemetry', 'Quota snapshot']],
  ['zh', ['主动探测', '被动遥测', '配额快照']],
  ['de', ['Aktive Prüfung', 'Passive Telemetrie', 'Kontingentübersicht']],
  ['fr', ['Sonde active', 'Télémétrie passive', 'Instantané des quotas']],
  ['ru', ['Активная проверка', 'Пассивная телеметрия', 'Снимок квоты']],
] as const)('renders mode badges from the %s locale', (locale, expected) => {
  const i18n = createI18n({ legacy: false, locale, messages })
  const wrapper = mount(defineComponent({
    setup() {
      const { modeLabel, modeBadgeClass } = useChannelMonitorFormat()
      return () => h('div', modes.map((mode) => h('span', { class: modeBadgeClass(mode) }, modeLabel(mode))))
    },
  }), { global: { plugins: [i18n] } })
  const badges = wrapper.findAll('span')
  expect(badges.map((badge) => badge.text())).toEqual(expected)
  expect(new Set(badges.map((badge) => badge.classes()[0])).size).toBe(3)
  wrapper.unmount()
})

describe('T37 locale parity', () => {
  it.each(['zh', 'de', 'fr', 'ru'] as const)('declares all T37 messages and matching interpolation tokens in %s', (locale) => {
    function verify(reference: Record<string, unknown>, translated: Record<string, unknown>) {
      expect(Object.keys(translated).sort()).toEqual(Object.keys(reference).sort())
      for (const [key, value] of Object.entries(reference)) {
        const translation = translated[key]
        if (typeof value === 'string') {
          expect(typeof translation).toBe('string')
          expect((translation as string).match(/\{\w+\}/g)?.sort()).toEqual(value.match(/\{\w+\}/g)?.sort())
        } else {
          verify(value as Record<string, unknown>, translation as Record<string, unknown>)
        }
      }
    }
    verify(en.monitorCommon.mode, messages[locale].monitorCommon.mode)
    verify(en.monitorCommon.account, messages[locale].monitorCommon.account)
    verify(en.admin.channels.intervalValidation, messages[locale].admin.channels.intervalValidation)
  })
})

describe('health_windows formatting and sample gate', () => {
  function mountFormatter(locale: 'en' | 'zh' = 'en') {
    const i18n = createI18n({ legacy: false, locale, messages })
    let api!: ReturnType<typeof useChannelMonitorFormat>
    const wrapper = mount(defineComponent({
      setup() {
        api = useChannelMonitorFormat()
        return () => h('div')
      },
    }), { global: { plugins: [i18n] } })
    return { api, wrapper }
  }

  it('shows em dash and sample hint for 0 and 9 samples with default minimum 10', () => {
    const { api, wrapper } = mountFormatter('en')
    const zero = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: null, sample_count: 0, minimum_sample: 10 }], 7, 100)
    expect(zero.isKnown).toBe(false)
    expect(zero.availabilityPct).toBeNull()
    expect(zero.text).toBe('—')
    expect(zero.sampleHint).toBe('Insufficient samples (0/10)')

    const nine = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: null, sample_count: 9, minimum_sample: 10 }], 7, 0)
    expect(nine.isKnown).toBe(false)
    expect(nine.availabilityPct).toBeNull()
    expect(nine.text).toBe('—')
    expect(nine.sampleHint).toBe('Insufficient samples (9/10)')
    wrapper.unmount()
  })

  it('shows localized zh sample hint and renders known 0% and 97.5% at 10 samples', () => {
    const { api, wrapper } = mountFormatter('zh')
    const unknown = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: null, sample_count: 3, minimum_sample: 10 }], 7, 100)
    expect(unknown.text).toBe('—')
    expect(unknown.sampleHint).toBe('样本不足 (3/10)')

    const zeroPct = api.resolveHealthWindow([{ days: 7, status: 'known', availability_pct: 0, sample_count: 10, minimum_sample: 10 }], 7, 99)
    expect(zeroPct.isKnown).toBe(true)
    expect(zeroPct.availabilityPct).toBe(0)
    expect(zeroPct.text).toBe('0.00%')
    expect(zeroPct.sampleHint).toBeNull()

    const partial = api.resolveHealthWindow([{ days: 7, status: 'known', availability_pct: 97.5, sample_count: 10, minimum_sample: 10 }], 7, 0)
    expect(partial.isKnown).toBe(true)
    expect(partial.availabilityPct).toBe(97.5)
    expect(partial.text).toBe('97.50%')
    expect(partial.sampleHint).toBeNull()
    wrapper.unmount()
  })

  it('gates 10 samples as unknown when minimum_sample is 20 and treats malformed entries defensively', () => {
    const { api, wrapper } = mountFormatter('en')
    const gated = api.resolveHealthWindow([{ days: 15, status: 'unknown', availability_pct: null, sample_count: 10, minimum_sample: 20 }], 15, 100)
    expect(gated.text).toBe('—')
    expect(gated.sampleHint).toBe('Insufficient samples (10/20)')

    const unknownWithPct = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: 80, sample_count: 5, minimum_sample: 10 }], 7, 80)
    expect(unknownWithPct.text).toBe('—')
    expect(unknownWithPct.isKnown).toBe(false)

    const knownWithNull = api.resolveHealthWindow([{ days: 7, status: 'known', availability_pct: null, sample_count: 10, minimum_sample: 10 }], 7, 80)
    expect(knownWithNull.text).toBe('—')
    expect(knownWithNull.isKnown).toBe(false)
    expect(knownWithNull.sampleHint).toBe('No valid data (10/10)')

    const unknownMeetingMin = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: null, sample_count: 10, minimum_sample: 10 }], 7, 80)
    expect(unknownMeetingMin.text).toBe('—')
    expect(unknownMeetingMin.isKnown).toBe(false)
    expect(unknownMeetingMin.sampleHint).toBe('No valid data (10/10)')
    expect(unknownMeetingMin.sampleHint).not.toContain('Insufficient samples')

    const missingCounts = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: null, sample_count: Number.NaN, minimum_sample: 10 }], 7, 80)
    expect(missingCounts.text).toBe('—')
    expect(missingCounts.isKnown).toBe(false)
    expect(missingCounts.sampleHint).toBe('No valid samples')
    wrapper.unmount()
  })

  it('keeps sample counts for unknown windows meeting minimum_sample in zh without reporting insufficient samples', () => {
    const { api, wrapper } = mountFormatter('zh')
    const unknownMeetingMin = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: null, sample_count: 10, minimum_sample: 10 }], 7, 99)
    expect(unknownMeetingMin.text).toBe('—')
    expect(unknownMeetingMin.isKnown).toBe(false)
    expect(unknownMeetingMin.sampleHint).toBe('暂无有效数据 (10/10)')
    expect(unknownMeetingMin.sampleHint).not.toContain('样本不足')

    const missingCounts = api.resolveHealthWindow([{ days: 7, status: 'unknown', availability_pct: null, sample_count: Number.NaN, minimum_sample: 10 }], 7, 99)
    expect(missingCounts.sampleHint).toBe('暂无有效样本')
    wrapper.unmount()
  })

  it('falls back to legacy fields when health_windows is absent', () => {
    const { api, wrapper } = mountFormatter('en')
    expect(api.formatAvailability({ primary_status: 'operational', availability_7d: 97.5 })).toBe('97.50%')
    expect(api.formatAvailability({ primary_status: 'failed', availability_7d: 0 })).toBe('0.00%')
    expect(api.formatAvailability({ primary_status: '', availability_7d: 0 })).toBe('-')
    expect(api.resolveHealthWindow(undefined, 15, 88.25).text).toBe('88.25%')
    wrapper.unmount()
  })

  it.each(['zh', 'de', 'fr', 'ru'] as const)('keeps health window message parity in %s', (locale) => {
    expect(messages[locale].monitorCommon.insufficientSamples).toBeTruthy()
    expect(messages[locale].monitorCommon.insufficientSamples.match(/\{\w+\}/g)?.sort()).toEqual(['{count}', '{min}'])
    expect(messages[locale].monitorCommon.healthWindowUnknown).toBeTruthy()
    expect(messages[locale].monitorCommon.healthWindowUnknownWithCount).toBeTruthy()
    expect(messages[locale].monitorCommon.healthWindowUnknownWithCount.match(/\{\w+\}/g)?.sort()).toEqual(['{count}', '{min}'])
  })
})
