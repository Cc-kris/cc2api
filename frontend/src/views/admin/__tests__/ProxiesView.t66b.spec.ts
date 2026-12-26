import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import type { Proxy } from '@/types'
import ProxiesView from '../ProxiesView.vue'

enableAutoUnmount(afterEach)
const mocks = vi.hoisted(() => ({ list: vi.fn(), getAll: vi.fn(), batchCreate: vi.fn(), showSuccess: vi.fn(), showError: vi.fn(), showInfo: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { proxies: { list: mocks.list, getAll: mocks.getAll, batchCreate: mocks.batchCreate } } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => mocks }))
vi.mock('@/composables/usePersistedPageSize', () => ({ getPersistedPageSize: () => 20 }))
const proxy: Proxy = { id: 1, name: 'proxy', protocol: 'https', host: 'proxy.example', port: 443, username: '', status: 'active', created_at: '', updated_at: '' }
const mountView = () => mount(ProxiesView, { global: { plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })], stubs: { AppLayout: { template: '<div><slot /></div>' }, TablePageLayout: { template: '<div><slot name="filters"/><slot name="table"/><slot name="pagination"/></div>' }, DataTable: { props: ['data'], template: '<div v-for="row in data" :key="row.id"><slot name="cell-select" :row="row"/><slot name="cell-actions" :row="row"/></div>' }, Pagination: true, Select: { props: ['modelValue', 'options'], template: '<select><option v-for="option in options" :key="option.value">{{ option.label }}</option></select>' }, BaseDialog: { props: ['show'], template: '<div v-if="show"><slot/><slot name="footer"/></div>' }, ConfirmDialog: true, Icon: true, ProxyAdBanner: true, PlatformTypeBadge: true } } })

beforeEach(() => { vi.resetAllMocks(); mocks.list.mockResolvedValue({ items: [proxy], total: 1, page: 1, page_size: 20, pages: 1 }); mocks.getAll.mockResolvedValue([proxy]); mocks.batchCreate.mockResolvedValue({ created: 1, skipped: 0 }) })

describe('proxy expiry and URL batch import', () => {
  it('sets the supported maximum on create and edit expiry controls', async () => {
    const wrapper = mountView(); await flushPromises()
    await wrapper.get('button.btn-primary').trigger('click')
    expect(wrapper.findAll('input[type="datetime-local"]').map((input) => input.attributes('max'))).toContain('9999-12-31T23:59')
    const edit = wrapper.findAll('button').find((button) => button.text().trim() === 'Edit')!
    await edit.trigger('click')
    await flushPromises()
    expect(wrapper.findAll('input[type="datetime-local"]').map((input) => input.attributes('max'))).toEqual(['9999-12-31T23:59', '9999-12-31T23:59'])
  })

  it('parses bracketed IPv6 with credentials and skips invalid entries before batchCreate', async () => {
    const wrapper = mountView(); await flushPromises()
    await wrapper.get('button.btn-primary').trigger('click')
    await wrapper.findAll('button').find((button) => button.text().includes('Quick Add'))!.trigger('click')
    const batch = wrapper.get('textarea')
    await batch.setValue('socks5h://user:secret@[2001:db8::1]:1080\nhttp://bad@[2001:db8:::1]:80\nhttp://bare::1:80\nhttp://proxy.test:abc\nftp://proxy.test:21\nhttp://proxy.test:65536\nhttps://good.test:443')
    const importButton = wrapper.findAll('button').find((button) => button.text().includes('Import 2 proxies'))
    expect(importButton).toBeDefined()
    await importButton!.trigger('click'); await flushPromises()
    expect(mocks.batchCreate).toHaveBeenCalledOnce()
    expect(mocks.batchCreate).toHaveBeenCalledWith([{ protocol: 'socks5h', host: '2001:db8::1', port: 1080, username: 'user', password: 'secret' }, { protocol: 'https', host: 'good.test', port: 443, username: '', password: '' }])
  })

  it('does not call batchCreate when every entry is invalid', async () => {
    const wrapper = mountView(); await flushPromises()
    await wrapper.get('button.btn-primary').trigger('click')
    await wrapper.findAll('button').find((button) => button.text().includes('Quick Add'))!.trigger('click')
    await wrapper.get('textarea').setValue('http://bare::1:80\nhttp://bad@[2001:db8:::1]:80\nftp://proxy.test:21')
    expect(wrapper.findAll('button').find((button) => button.text().includes('Import 0 proxies'))?.attributes('disabled')).toBeDefined()
    expect(mocks.batchCreate).not.toHaveBeenCalled()
  })

  it('does not log rejected request details that may contain credentials', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const requestError = new Error('request failed: user:secret@proxy.test')
    Object.assign(requestError, { config: { data: 'user:secret@proxy.test' } })
    mocks.batchCreate.mockRejectedValueOnce(requestError)
    const wrapper = mountView(); await flushPromises()
    await wrapper.get('button.btn-primary').trigger('click')
    await wrapper.findAll('button').find((button) => button.text().includes('Quick Add'))!.trigger('click')
    await wrapper.get('textarea').setValue('https://user:secret@proxy.test:443')
    await wrapper.findAll('button').find((button) => button.text().includes('Import 1 proxies'))!.trigger('click')
    await flushPromises()
    expect(consoleError).toHaveBeenCalledWith('Error batch creating proxies')
    expect(JSON.stringify(consoleError.mock.calls)).not.toContain('secret')
    consoleError.mockRestore()
  })
})
