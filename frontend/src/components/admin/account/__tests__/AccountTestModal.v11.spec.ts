import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createI18n } from 'vue-i18n'
import type { Account } from '@/types'

const getAvailableModels = vi.hoisted(() => vi.fn())
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: { getAvailableModels },
  },
}))
vi.mock('@/components/common/BaseDialog.vue', () => ({
  default: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
}))
vi.mock('@/components/common/Select.vue', () => ({
  default: {
    props: ['modelValue', 'options'],
    emits: ['update:modelValue'],
    template: '<select data-testid="model-select" :value="modelValue"><option v-for="o in options" :key="o.id" :value="o.id">{{ o.display_name }}</option></select>',
  },
}))
vi.mock('@/components/icons/Icon.vue', () => ({ default: true }))
vi.mock('@/components/common/TextArea.vue', () => ({ default: true }))
vi.mock('../AccountTestMediaFields.vue', () => ({ default: { template: '<div />', methods: { collect: () => ({}), reset: () => {} } } }))

import AccountTestModal from '../AccountTestModal.vue'

const i18n = createI18n({ legacy: false, locale: 'en', messages: { en: {} } })

const makeAccount = (platform: string): Account => ({
  id: 55,
  name: `${platform} acc`,
  platform,
  type: 'apikey',
  status: 'active',
} as Account)

beforeEach(() => {
  setActivePinia(createPinia())
  vi.clearAllMocks()
})

describe('admin/account/AccountTestModal V11 default model selection', () => {
  it.each(['opencode_go', 'minimax', 'command_code', 'cline', 'typesafe'] as const)(
    'picks the backend-ordered first model for %s instead of sonnet',
    async (platform) => {
      getAvailableModels.mockResolvedValueOnce([
        { id: `${platform}-default`, display_name: `${platform}-default` },
        { id: 'anthropic/claude-sonnet-4-6', display_name: 'Sonnet' },
      ])
      const wrapper = mount(AccountTestModal, {
        props: { show: false, account: makeAccount(platform) },
        global: { plugins: [i18n] },
      })
      await wrapper.setProps({ show: true })
      await flushPromises()
      expect((wrapper.get('[data-testid="model-select"]').element as HTMLSelectElement).value).toBe(`${platform}-default`)
    },
  )

  it('keeps sonnet preference for anthropic accounts', async () => {
    getAvailableModels.mockResolvedValueOnce([
      { id: 'claude-haiku-4-5', display_name: 'Haiku' },
      { id: 'claude-sonnet-4-6', display_name: 'Sonnet' },
    ])
    const wrapper = mount(AccountTestModal, {
      props: { show: false, account: makeAccount('anthropic') },
      global: { plugins: [i18n] },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect((wrapper.get('[data-testid="model-select"]').element as HTMLSelectElement).value).toBe('claude-sonnet-4-6')
  })

  it('allows starting a test when candidate list is empty for provider-ordered platforms', async () => {
    getAvailableModels.mockResolvedValueOnce([])
    const wrapper = mount(AccountTestModal, {
      props: { show: false, account: makeAccount('cline') },
      global: { plugins: [i18n] },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    const startBtn = wrapper.findAll('button').find((b) => b.attributes('aria-disabled') !== undefined)
    expect(startBtn?.attributes('aria-disabled')).toBe('false')
  })
})
