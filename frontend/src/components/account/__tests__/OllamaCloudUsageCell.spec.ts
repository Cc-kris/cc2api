import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import OllamaCloudUsageCell from '../OllamaCloudUsageCell.vue'
import type { AccountUsageInfo } from '@/types'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import de from '@/i18n/locales/de'
import fr from '@/i18n/locales/fr'
import ru from '@/i18n/locales/ru'

const messages = { en, zh, de, fr, ru }
const empty = { updated_at: '2026-08-29T00:00:00Z', five_hour: null, seven_day: null, seven_day_sonnet: null }
const window = (utilization: number, resets_at: string | null = null) => ({ utilization, resets_at, remaining_seconds: 0 })
const render = (props: { usage?: AccountUsageInfo | null; loading?: boolean; error?: string }) =>
  mount(OllamaCloudUsageCell, { props, global: { plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })] } })

describe('OllamaCloudUsageCell', () => {
  it('shows both official windows without requiring local stats', () => {
    const wrapper = render({ usage: { ...empty, source: 'official', five_hour: window(0, '2026-08-29T02:00:00Z'), seven_day: window(132.25) } })
    expect(wrapper.text()).toContain('Official Ollama Cloud usage')
    expect(wrapper.findAll('dt').map(label => label.text())).toEqual(['5 hours', '7 days'])
    expect(wrapper.text()).toContain('0%')
    expect(wrapper.text()).toContain('132.25%')
    expect(wrapper.text()).toContain('Resets')
  })

  it('shows an available weekly window without inventing a five-hour value', () => {
    const wrapper = render({ usage: { ...empty, source: 'official', seven_day: window(41) } })
    expect(wrapper.findAll('dt').map(label => label.text())).toEqual(['7 days'])
    expect(wrapper.text()).not.toContain('Resets')
  })

  it.each(['estimate', 'passive'] as const)('labels %s five-hour request and token data as local', (source) => {
    const wrapper = render({ usage: {
      ...empty,
      source,
      five_hour: {
        ...window(0),
        window_stats: { requests: 12, tokens: 12345, cost: 0.2, standard_cost: 0.2, user_cost: 0.3 }
      }
    } })
    expect(wrapper.text()).toContain('12 requests · 12,345 tokens')
    expect(wrapper.text()).toContain('Local estimate · 5 hours')
    expect(wrapper.text()).not.toContain('Official Ollama Cloud usage')
    expect(wrapper.text()).not.toContain('%')
  })

  it('keeps loading, error and empty states explicit', () => {
    expect(render({ loading: true }).find('.animate-pulse').exists()).toBe(true)
    expect(render({ error: 'failed' }).text()).toContain('failed')
    expect(render({ usage: null }).text()).toContain('—')
  })

  it.each(Object.entries(messages))('%s supplies all Ollama session and usage messages', (_locale, catalog) => {
    expect(Object.keys(catalog.admin.accounts.ollamaCloud).sort()).toEqual(Object.keys(en.admin.accounts.ollamaCloud).sort())
  })
})
