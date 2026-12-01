import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import AccountImport from '../ImportDataModal.vue'
import ProxyImport from '../../proxy/ImportDataModal.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const { importAccounts, importProxies, showError, showSuccess } = vi.hoisted(() => ({
  importAccounts: vi.fn(), importProxies: vi.fn(), showError: vi.fn(), showSuccess: vi.fn(),
}))
vi.mock('@/api/admin', () => ({ adminAPI: {
  accounts: { importData: importAccounts }, proxies: { importData: importProxies },
} }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess }) }))

const variants = [
  { component: AccountImport, kind: 'accounts', importData: importAccounts, options: { skip_default_group_bind: true } },
  { component: ProxyImport, kind: 'proxies', importData: importProxies, options: {} },
] as const

describe.each(variants)('$kind import picker', ({ component, kind, importData, options }) => {
  beforeEach(() => {
    vi.clearAllMocks()
    importData.mockResolvedValue({ proxy_created: 0, proxy_reused: 0, proxy_failed: 0, account_created: 0, account_failed: 0, errors: [] })
  })

  it.each([['en', en], ['zh', zh]] as const)('cancels, rejects malformed JSON and only submits the reselected file (%s)', async (locale, messages) => {
    const wrapper = mount(component, {
      props: { show: true },
      global: {
        plugins: [createI18n({ legacy: false, locale, messages: { [locale]: messages } })],
        stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } },
      },
    })
    const picker = wrapper.get('input[type=file]')
    const status = wrapper.get('[role=status]')
    const error = wrapper.get('[role=alert]')
    function file(name: string, text: string) {
      const value = new File([text], name, { type: 'application/json' })
      Object.defineProperty(value, 'text', { value: () => Promise.resolve(text) })
      return value
    }
    async function choose(selected: File) {
      Object.defineProperty(picker.element, 'files', { configurable: true, value: [selected] })
      await picker.trigger('change')
    }
    const submit = () => wrapper.get('form').trigger('submit')

    expect(wrapper.text()).toContain(messages.common.chooseFile)
    const valid = file('sample.json', '{"accounts":[],"proxies":[]}')
    await choose(valid)
    expect(status.text()).toContain('sample.json')
    await picker.trigger('cancel')
    await submit()
    expect(status.text()).toBe(messages.common.noFileSelected)
    expect(error.text()).toBe(messages.admin[kind].dataImportSelectFile)
    expect(importData).not.toHaveBeenCalled()

    await choose(file('invalid.json', '{'))
    await submit()
    await flushPromises()
    expect(error.text()).toBe(messages.admin[kind].dataImportParseFailed)
    expect(importData).not.toHaveBeenCalled()

    await choose(valid)
    await submit()
    await flushPromises()
    expect(importData).toHaveBeenCalledTimes(1)
    expect(importData).toHaveBeenCalledWith({ data: { accounts: [], proxies: [] }, ...options })
    expect(wrapper.emitted('imported')).toHaveLength(1)
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    expect(status.text()).toBe(messages.common.noFileSelected)
    wrapper.unmount()
  })
})
