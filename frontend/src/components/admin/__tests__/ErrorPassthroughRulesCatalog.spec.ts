import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import ErrorPassthroughRulesModal from '@/components/admin/ErrorPassthroughRulesModal.vue'
import type { ErrorPassthroughRule, UpdateRuleRequest } from '@/api/admin/errorPassthrough'
import { BUILTIN_PLATFORM_CATALOG, resetPlatformCatalog, setPlatformCatalog } from '@/constants/platformCatalog'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const api = vi.hoisted(() => ({ list: vi.fn(), update: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { errorPassthrough: api } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))

const provider = 'rule_test_provider'
const noGateway = 'rule_test_no_gateway'
const historical = 'older_rule_platform'
const providerLabel = 'Catalog Fixture'
const rule: ErrorPassthroughRule = {
  id: 8,
  name: 'Fixture rule',
  enabled: true,
  priority: 3,
  error_codes: [429],
  keywords: [],
  match_mode: 'any',
  platforms: [provider, historical],
  passthrough_code: true,
  response_code: null,
  passthrough_body: true,
  custom_message: null,
  skip_monitoring: false,
  description: null,
  created_at: '',
  updated_at: '',
}

beforeEach(() => {
  vi.resetAllMocks()
  setPlatformCatalog({ platforms: [
    ...BUILTIN_PLATFORM_CATALOG.platforms,
    { id: provider, display_name: providerLabel, gateway: 'openai', cn_provider: false, group_platform: true, quota_platform: true },
    { id: noGateway, display_name: 'Gatewayless Fixture', gateway: 'none', cn_provider: false, group_platform: true, quota_platform: true },
  ] })
  let saved = { ...rule, platforms: [...rule.platforms] }
  api.list.mockImplementation(async () => [saved])
  api.update.mockImplementation(async (_id: number, update: UpdateRuleRequest) => {
    saved = { ...saved, ...update }
    return saved
  })
})

afterEach(() => resetPlatformCatalog())

describe('ErrorPassthroughRulesModal catalog', () => {
  it.each([['en', 'Zhipu'], ['zh', '智谱']] as const)('uses catalog names in %s while saving IDs', async (locale, localizedZhipu) => {
    const messages = { en, zh }
    const i18n = createI18n({ legacy: false, locale, messages, missingWarn: false })
    const wrapper = mount(ErrorPassthroughRulesModal, {
      props: { show: false },
      global: {
        plugins: [i18n],
        stubs: {
          BaseDialog: { props: ['show'], template: '<section v-if="show"><slot /><slot name="footer" /></section>' },
          ConfirmDialog: true,
          Icon: true,
        },
      },
    })
    try {
      const label = (id: string) => wrapper.find(`label:has(input[value="${id}"])`)
      const checkbox = (id: string) => wrapper.get<HTMLInputElement>(`input[type="checkbox"][value="${id}"]`)
      const edit = () => wrapper.get(`button[title="${messages[locale].common.edit}"]`).trigger('click')
      await wrapper.setProps({ show: true })
      await flushPromises()

      const badges = wrapper.findAll('table tbody tr td:nth-child(4) .badge')
      expect(badges.map(badge => badge.text())).toEqual([providerLabel, historical])
      for (const badge of badges) {
        expect(badge.classes()).toContain('text-neutral-600')
        expect(badge.classes()).not.toContain('badge-primary')
      }

      await edit()
      expect(label(provider).text()).toBe(providerLabel)
      expect(label('zhipu').text()).toBe(localizedZhipu)
      expect(label(noGateway).exists()).toBe(false)
      expect(label(historical).exists()).toBe(false)
      expect(checkbox(provider).element.checked).toBe(true)
      await checkbox('zhipu').setValue(true)
      await wrapper.get('form').trigger('submit')
      await flushPromises()

      expect(api.update).toHaveBeenCalledTimes(1)
      expect(api.update).toHaveBeenCalledWith(rule.id, expect.objectContaining({
        platforms: [provider, historical, 'zhipu'],
      }))
      expect(api.list).toHaveBeenCalledTimes(2)
      await edit()
      expect(checkbox(provider).element.checked).toBe(true)
      expect(checkbox('zhipu').element.checked).toBe(true)
    } finally {
      wrapper.unmount()
    }
  })
})
