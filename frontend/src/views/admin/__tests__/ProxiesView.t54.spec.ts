import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'

import en from '@/i18n/locales/en'
import type { Proxy } from '@/types'
import ProxiesView from '../ProxiesView.vue'
import LocalFilePicker from '@/components/common/LocalFilePicker.vue'
import { restoreAccounts } from '@/api/admin/proxies'

enableAutoUnmount(afterEach)

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  getAll: vi.fn(),
  getProxyAccounts: vi.fn(),
  restoreAccounts: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  delete: vi.fn(),
  batchDelete: vi.fn(),
  batchCreate: vi.fn(),
  importData: vi.fn(),
  post: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
  showInfo: vi.fn()
}))

vi.mock('@/api/admin', () => ({ adminAPI: { proxies: mocks } }))
vi.mock('@/api/client', () => ({ apiClient: { post: mocks.post } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => mocks }))

const proxy = (overrides: Partial<Proxy> = {}): Proxy => ({
  id: 1,
  name: 'Test proxy',
  protocol: 'http',
  host: 'proxy.example',
  port: 8080,
  username: 'existing-user',
  password: 'existing-password',
  status: 'active',
  expires_at: null,
  fallback_mode: 'none',
  backup_proxy_id: null,
  expiry_warn_days: 7,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  ...overrides
})

const makeMount = async () => {
  const wrapper = mount(ProxiesView, {
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', messages: { en } })],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>'
        },
        DataTable: {
          inheritAttrs: false,
          props: ['data'],
          template: `<div v-for="row in data" :key="row.id" class="proxy-row">
            <slot name="cell-select" :row="row" />
            <slot name="cell-actions" :row="row" />
            <slot name="cell-account_count" :row="row" :value="row.account_count" />
          </div>`
        },
        Pagination: {
          props: ['page'],
          template: `<button class="page" @click="$emit('update:page', 3)">{{ page }}</button>`
        },
        Select: {
          props: ['modelValue', 'options'],
          emits: ['update:modelValue', 'change'],
          template: `<select :value="modelValue"
            @change="$emit('update:modelValue', $event.target.value); $emit('change')">
            <option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option>
          </select>`
        },
        BaseDialog: {
          props: ['show'],
          template: '<section v-if="show"><slot /><slot name="footer" /></section>'
        },
        ConfirmDialog: {
          props: ['show'],
          template: `<button v-if="show" class="confirm" @click="$emit('confirm')" />`
        },
        LocalFilePicker: true,
        Icon: true,
        ProxyAdBanner: true,
        PlatformTypeBadge: true
      }
    }
  })
  await flushPromises()
  return wrapper
}

type View = Awaited<ReturnType<typeof makeMount>>
const button = (view: View, label: string, selector = 'button') => {
  const found = view.findAll(selector).find((item) => item.text() === label)
  if (!found) throw new Error('Missing button: ' + label)
  return found
}

const listed = (item: Proxy) => mocks.list.mockResolvedValue({ items: [item], total: 100, pages: 5 })

beforeEach(() => {
  vi.resetAllMocks()
  listed(proxy())
  mocks.getAll.mockResolvedValue([proxy()])
  mocks.batchCreate.mockResolvedValue({ created: 1, skipped: 0 })
  mocks.batchDelete.mockResolvedValue({ deleted_ids: [1], skipped: [] })
  mocks.restoreAccounts.mockResolvedValue({ restored_ids: [], skipped_ids: [] })
})

describe('proxy filters and backup options', () => {
  it.each([
    { field: 'protocol', value: 'https', index: 0 },
    { field: 'status', value: 'inactive', index: 1 }
  ])('resets page three on a $field change', async ({ field, value, index }) => {
    const view = await makeMount()
    await view.get('.page').trigger('click')
    expect(view.get('.page').text()).toBe('3')
    await view.findAll('select')[index].setValue(value)
    expect(view.get('.page').text()).toBe('1')
    expect(mocks.list).toHaveBeenLastCalledWith(
      1, expect.any(Number), expect.objectContaining({ [field]: value }), expect.any(Object)
    )
  })

  it('reloads eligible candidates on each open and excludes the edited proxy', async () => {
    const view = await makeMount()
    mocks.getAll.mockResolvedValue([
      proxy(),
      proxy({ id: 2, name: 'Available' }),
      proxy({ id: 3, status: 'inactive' }),
      proxy({ id: 4, status: 'expired' }),
      proxy({ id: 5, expires_at: '2000-01-01T00:00:00Z' })
    ])
    for (const action of ['Create Proxy', 'Edit']) {
      mocks.getAll.mockClear()
      await button(view, action).trigger('click')
      await flushPromises()
      expect(mocks.getAll).toHaveBeenCalledOnce()
      const select = view.findAll('form select').find((item) => item.find('[value="proxy"]').exists())
      await select!.setValue('proxy')
      const labels = view.findAll('form select').at(-1)!.findAll('option').map((o) => o.text())
      expect(labels).toEqual(action === 'Edit' ? ['Not set', 'Available'] : ['Not set', 'Test proxy', 'Available'])
      await button(view, 'Cancel').trigger('click')
    }
  })

  it.each(['create', 'batchCreate', 'update', 'delete', 'batchDelete'] as const)(
    'refreshes candidates and list after %s succeeds', async (action) => {
      const view = await makeMount()
      if (action === 'create' || action === 'batchCreate') {
        await button(view, 'Create Proxy').trigger('click')
        if (action === 'batchCreate') {
          await button(view, 'Quick Add').trigger('click')
          await view.get('textarea').setValue('http://proxy.example:8000')
        } else {
          const inputs = view.findAll('#create-proxy-form input[type="text"]')
          await inputs[0].setValue('new')
          await inputs[1].setValue('proxy.example')
        }
      } else if (action === 'update') {
        await button(view, 'Edit').trigger('click')
      } else if (action === 'delete') {
        await button(view, 'Delete', '.proxy-row button').trigger('click')
      } else {
        await view.get('.proxy-row input').setValue(true)
        await view.get('button.btn-danger').trigger('click')
      }
      mocks.getAll.mockClear()
      mocks.list.mockClear()
      if (action === 'create' || action === 'update') await view.get('form').trigger('submit')
      else if (action === 'batchCreate') await button(view, 'Import 1 proxies').trigger('click')
      else await view.get('.confirm').trigger('click')
      await flushPromises()
      expect(mocks[action]).toHaveBeenCalledOnce()
      expect(mocks.getAll).toHaveBeenCalledOnce()
      expect(mocks.list).toHaveBeenCalledOnce()
    }
  )
})

describe('proxy JSON imports', () => {
  it.each([
    { created: 1, reused: 0, failed: 1, refresh: 1 },
    { created: 0, reused: 1, failed: 1, refresh: 1 },
    { created: 0, reused: 0, failed: 1, refresh: 0 },
    { created: 1, reused: 0, failed: 0, refresh: 1 }
  ])('created $created, reused $reused, failed $failed', async ({ created, reused, failed, refresh }) => {
    mocks.importData.mockResolvedValue({
      proxy_created: created, proxy_reused: reused, proxy_failed: failed,
      errors: failed ? [{ kind: 'proxy', message: 'Invalid proxy record' }] : []
    })
    const view = await makeMount()
    await button(view, 'Import').trigger('click')
    view.getComponent(LocalFilePicker).vm.$emit('select', { name: 'test.json', text: async () => '{}' })
    await view.get('#import-proxy-data-form').trigger('submit')
    await flushPromises()
    expect(mocks.importData).toHaveBeenCalledOnce()
    expect(mocks.getAll).toHaveBeenCalledTimes(1 + refresh)
    expect(mocks.list).toHaveBeenCalledTimes(1 + refresh)
    expect(view.find('#import-proxy-data-form').exists()).toBe(Boolean(failed))
    if (failed) {
      expect(mocks.showError).toHaveBeenCalledWith('Import completed with errors: failed 1')
      expect(view.text()).toContain('Invalid proxy record')
      expect(mocks.showSuccess).not.toHaveBeenCalled()
    } else {
      expect(mocks.showSuccess).toHaveBeenCalledOnce()
    }
  })
})

describe('credential edits', () => {
  const edit = async () => {
    const view = await makeMount()
    await button(view, 'Edit').trigger('click')
    return view
  }

  const submit = async (view: View) => {
    await view.get('#edit-proxy-form').trigger('submit')
    await flushPromises()
  }

  it.each([
    { field: 'neither', value: '', expected: {} },
    { field: 'username', value: ' new-user ', expected: { username: 'new-user' } },
    { field: 'password', value: ' new-value ', expected: { password: 'new-value' } }
  ])('includes only the dirty credential ($field)', async ({ field, value, expected }) => {
    listed(proxy({ password: undefined }))
    const view = await edit()
    if (field !== 'neither') await view.get('[data-testid="edit-proxy-' + field + '"]').setValue(value)
    await submit(view)
    expect(mocks.update).toHaveBeenCalledOnce()
    const payload = mocks.update.mock.calls[0][1]
    expect('username' in payload).toBe('username' in expected)
    expect('password' in payload).toBe('password' in expected)
    expect(payload).toMatchObject(expected)
  })

  it.each([['', ''], ['  ', null], [null, ''], [null, '  ']])(
    'sends explicit double clear for %j and %j', async (username, password) => {
      const view = await edit()
      await view.get('[data-testid="edit-proxy-username"]').setValue('')
      await view.get('[data-testid="edit-proxy-password"]').setValue('')
      // A native input only produces strings. Exercise nulls at the form boundary.
      const state = view.vm as unknown as { editForm: { username: string | null, password: string | null } }
      Object.assign(state.editForm, { username, password })
      await submit(view)
      expect(mocks.update).toHaveBeenCalledWith(1, expect.objectContaining({ username: '', password: '' }))
    }
  )

  it.each([['', undefined], [undefined, '  '], ['', 'new-value'], ['new-user', '']])(
    'blocks a one-sided clear (%j, %j)', async (username, password) => {
      const view = await edit()
      if (username !== undefined) await view.get('[data-testid="edit-proxy-username"]').setValue(username)
      if (password !== undefined) await view.get('[data-testid="edit-proxy-password"]').setValue(password)
      await submit(view)
      expect(mocks.showError).toHaveBeenCalledWith(en.admin.proxies.leaveEmptyToKeep)
      expect(mocks.update).not.toHaveBeenCalled()
      expect(view.find('#edit-proxy-form').exists()).toBe(true)
    }
  )
})

describe('restore selection', () => {
  const open = async (ids: number[]) => {
    listed(proxy({ account_count: ids.length }))
    mocks.getProxyAccounts.mockResolvedValue(ids.map((id) => ({
      id, name: 'Account ' + id, platform: 'openai', type: 'apikey'
    })))
    const view = await makeMount()
    await view.get('.proxy-row > button').trigger('click')
    await flushPromises()
    return view
  }

  it('selects only valid unique IDs, supports toggles and sends just the checked subset', async () => {
    const view = await open([5, 7, 7, 0, -1, 1.5, Number.MAX_SAFE_INTEGER + 1])
    const all = view.get<HTMLInputElement>('[data-testid="restore-accounts-select-all"]')
    const rows = view.findAll<HTMLInputElement>('[data-testid="restore-account-checkbox"]')
    expect(all.element.checked).toBe(true)
    expect(all.attributes('aria-label')).toBe('Select all')
    expect(view.text()).toContain('(2 selected)')
    expect(rows.slice(3).every((row) => row.element.disabled && !row.element.checked)).toBe(true)
    await rows[0].setValue(false)
    expect(all.element.checked).toBe(false)
    await rows[0].setValue(true)
    expect(all.element.checked).toBe(true)
    await all.setValue(false)
    const restore = button(view, 'Restore accounts')
    expect(restore.attributes('disabled')).toBeDefined()
    const state = view.vm as unknown as { handleRestoreAccounts: () => Promise<void> }
    await state.handleRestoreAccounts()
    expect(mocks.restoreAccounts).not.toHaveBeenCalled()
    await all.setValue(true)
    await rows[0].setValue(false)
    expect(view.text()).toContain('(1 selected)')
    await restore.trigger('click')
    await flushPromises()
    expect(mocks.restoreAccounts).toHaveBeenCalledWith(1, [7])
    expect(mocks.showInfo).toHaveBeenCalledWith('No accounts to restore')
    expect(view.find('section').exists()).toBe(false)
  })

  it('waits for the first 5000 before restoring the last two and totals the results', async () => {
    const ids = Array.from({ length: 5002 }, (_, i) => i + 1)
    let finishFirst!: () => void
    mocks.restoreAccounts.mockImplementationOnce(() => new Promise((resolve) => {
      finishFirst = () => resolve({ restored_ids: ids.slice(0, 5000), skipped_ids: [] })
    })).mockResolvedValueOnce({ restored_ids: [5001, 5002], skipped_ids: [] })
    const view = await open(ids)
    const restore = button(view, 'Restore accounts')
    await restore.trigger('click')
    expect(restore.attributes('disabled')).toBeDefined()
    expect(mocks.restoreAccounts).toHaveBeenCalledOnce()
    expect(mocks.restoreAccounts).toHaveBeenCalledWith(1, ids.slice(0, 5000))
    finishFirst()
    await flushPromises()
    expect(mocks.restoreAccounts).toHaveBeenCalledTimes(2)
    expect(mocks.restoreAccounts).toHaveBeenLastCalledWith(1, [5001, 5002])
    expect(mocks.showSuccess).toHaveBeenCalledWith('Restored 5002 accounts')
    expect(mocks.list).toHaveBeenCalledTimes(2)
    expect(view.find('section').exists()).toBe(false)
  }, 15000)
})

describe('restoreAccounts API', () => {
  it('deduplicates in input order before enforcing the batch limit', async () => {
    mocks.post.mockResolvedValue({ data: { restored_ids: [9, 2], skipped_ids: [] } })
    await restoreAccounts(4, [9, 2, ...Array(5000).fill(9)])
    expect(mocks.post).toHaveBeenCalledWith('/admin/proxies/4/restore-accounts', { account_ids: [9, 2] })
  })

  it.each([
    { label: 'empty', ids: [] },
    { label: 'missing', ids: undefined },
    { label: 'non-array', ids: '5' },
    { label: 'zero', ids: [1, 0] },
    { label: 'negative', ids: [-1] },
    { label: 'fractional', ids: [1.5] },
    { label: 'NaN', ids: [Number.NaN] },
    { label: 'unsafe', ids: [Number.MAX_SAFE_INTEGER + 1] },
    { label: 'over limit', ids: Array.from({ length: 5001 }, (_, i) => i + 1) }
  ])('rejects $label IDs without posting', async ({ ids }) => {
    await expect(restoreAccounts(4, ids as number[])).rejects.toThrow()
    expect(mocks.post).not.toHaveBeenCalled()
  })
})
