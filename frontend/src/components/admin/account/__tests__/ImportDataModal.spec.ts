import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import AccountImport from '../ImportDataModal.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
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

const importResult = { proxy_created: 3, proxy_reused: 0, proxy_failed: 0, account_created: 3, account_failed: 0, errors: [] }
function importFile(name: string, payload: unknown, type = 'application/json') {
  const text = typeof payload === 'string' ? payload : JSON.stringify(payload)
  const file = new File([text], name, { type })
  Object.defineProperty(file, 'text', { value: vi.fn().mockResolvedValue(text) })
  return file
}
function mountAccountImport() {
  return mount(AccountImport, {
    props: { show: true },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })],
      stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } }
    }
  })
}
async function chooseFiles(wrapper: ReturnType<typeof mountAccountImport>, files: File[]) {
  const picker = wrapper.get('input[type=file]')
  Object.defineProperty(picker.element, 'files', { configurable: true, value: files })
  await picker.trigger('change')
}

describe('account multi-file import (V09-AC38)', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    importAccounts.mockResolvedValue(importResult)
  })

  it('keeps nested drag highlight stable and combines three JSON exports into exactly one request', async () => {
    const wrapper = mountAccountImport()
    const zone = wrapper.get('[data-testid="account-import-dropzone"]')
    const nested = zone.get('button')
    await zone.trigger('dragenter')
    await nested.trigger('dragenter')
    await nested.trigger('dragleave')
    expect(zone.classes()).toContain('border-primary-400')
    await zone.trigger('dragleave')
    expect(zone.classes()).toContain('border-gray-300')
    const payloads = [1, 2, 3].map(id => ({
      type: 'sub2api-data', version: 1, exported_at: '2026-01-01T00:00:00Z',
      accounts: [{ name: `fixture-account-${id}` }], proxies: [{ proxy_key: `fixture-proxy-${id}` }],
      skipped_shadows: id
    }))
    const selected = [
      importFile('one.JSON', payloads[0], ''),
      importFile('two.json', payloads[1]),
      importFile('three.export', payloads[2]),
      importFile('ignored.txt', 'invalid', 'text/plain')
    ]
    await zone.trigger('dragenter')
    await zone.trigger('drop', { dataTransfer: { files: selected } })
    expect(zone.classes()).not.toContain('border-primary-400')
    expect(wrapper.get('[role=status]').text()).not.toContain('ignored.txt')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(importAccounts).toHaveBeenCalledTimes(1)
    expect(importAccounts).toHaveBeenCalledWith({
      data: {
        type: 'sub2api-data', version: 1, exported_at: expect.any(String),
        accounts: payloads.flatMap(item => item.accounts), proxies: payloads.flatMap(item => item.proxies),
        skipped_shadows: 6
      },
      skip_default_group_bind: true
    })
    expect(importAccounts.mock.calls[0]![0].data.exported_at).not.toBe(payloads[0]!.exported_at)
    expect(selected[3]!.text).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('supports the multi-select picker and rejects an all-non-JSON selection', async () => {
    const wrapper = mountAccountImport()
    expect(wrapper.get('input[type=file]').attributes('multiple')).toBeDefined()
    await chooseFiles(wrapper, [importFile('ignored.txt', '{}', 'text/plain')])
    expect(wrapper.get('[role=alert]').text()).toBe(en.admin.accounts.dataImportSelectFile)
    await wrapper.get('form').trigger('submit')
    expect(importAccounts).not.toHaveBeenCalled()
    await chooseFiles(wrapper, [importFile('one.json', { accounts: [], proxies: [] }), importFile('two.json', { accounts: [], proxies: [] })])
    expect(wrapper.get('[role=status]').text()).toContain('one.json, two.json')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(importAccounts).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it.each(['{', 'null', '[]', '{"accounts":{}}', '{"accounts":[],"proxies":"bad"}', '{"accounts":[]}', '{"proxies":[]}'])('does not send any request when one selected JSON is malformed: %s', async malformed => {
    const wrapper = mountAccountImport()
    await chooseFiles(wrapper, [importFile('valid.json', { accounts: [], proxies: [] }), importFile('bad.json', malformed)])
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(importAccounts).not.toHaveBeenCalled()
    expect(wrapper.get('[role=alert]').text()).toBe(en.admin.accounts.dataImportParseFailed)
    wrapper.unmount()
  })

  it.each([{ type: 'other' }, { version: 2 }])('rejects the unsupported export header %j before merging', async header => {
    const wrapper = mountAccountImport()
    await chooseFiles(wrapper, [
      importFile('valid.json', { type: 'sub2api-data', version: 1, accounts: [], proxies: [] }),
      importFile('invalid.json', { accounts: [], proxies: [], ...header }),
    ])
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(importAccounts).not.toHaveBeenCalled()
    expect(wrapper.get('[role=alert]').text()).toBe(en.admin.accounts.dataImportInvalidFile.replace('{name}', 'invalid.json'))
    wrapper.unmount()
  })

  it('checks the combined byte limit before reading any selected files', async () => {
    const wrapper = mountAccountImport()
    const selected = ['one.json', 'two.json'].map(name => {
      const file = importFile(name, { accounts: [], proxies: [] })
      Object.defineProperty(file, 'size', { value: 11 * 1024 * 1024 })
      return file
    })
    await chooseFiles(wrapper, selected)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(importAccounts).not.toHaveBeenCalled()
    for (const file of selected) expect(file.text).not.toHaveBeenCalled()
    expect(wrapper.get('[role=alert]').text()).toBe(en.admin.accounts.dataImportFileTooLarge.replace('{max}', '20 MiB'))
    wrapper.unmount()
  })

  it('locks selection, repeated submits and every close path until the import completes', async () => {
    let resolve!: (value: typeof importResult) => void
    importAccounts.mockReturnValue(new Promise(done => { resolve = done }))
    const wrapper = mountAccountImport()
    await chooseFiles(wrapper, [importFile('selected.json', { accounts: [], proxies: [] })])
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.get('input[type=file]').attributes('disabled')).toBeDefined()
    await chooseFiles(wrapper, [importFile('replacement.json', { accounts: [{ name: 'replacement' }], proxies: [] })])
    await wrapper.get('[data-testid="account-import-dropzone"]').trigger('drop', { dataTransfer: { files: [importFile('drop.json', {})] } })
    await wrapper.get('input[type=file]').trigger('cancel')
    await wrapper.get('form').trigger('submit')
    wrapper.findComponent(BaseDialog).vm.$emit('close')
    await wrapper.findAll('button').find(button => button.text() === en.common.cancel)!.trigger('click')
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(wrapper.get('[role=status]').text()).toContain('selected.json')
    expect(importAccounts).toHaveBeenCalledTimes(1)
    resolve(importResult)
    await flushPromises()
    wrapper.findComponent(BaseDialog).vm.$emit('close')
    expect(wrapper.emitted('close')).toHaveLength(1)
    wrapper.unmount()
  })
})
