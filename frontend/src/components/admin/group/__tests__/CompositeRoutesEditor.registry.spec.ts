import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { CompositeModelRoute, CompositeRoutePreview } from '@/types'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import CompositeRoutesEditor from '../CompositeRoutesEditor.vue'

const mocks = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
  preview: vi.fn()
}))

vi.mock('@/api/admin/groups', () => ({
  listCompositeRoutes: mocks.list,
  createCompositeRoute: mocks.create,
  updateCompositeRoute: mocks.update,
  deleteCompositeRoute: mocks.remove,
  previewCompositeRoute: mocks.preview
}))

const route: CompositeModelRoute = {
  id: 2,
  public_model: 'public-alias',
  match_type: 'prefix',
  target_platform: 'openai',
  upstream_model: 'gpt-5.4',
  endpoint: 'responses',
  priority: 10,
  enabled: true,
  notes: 'test route'
}

const stubs = {
  BaseDialog: { props: ['show', 'title'], template: '<div v-if="show"><h2>{{ title }}</h2><slot /><slot name="footer" /></div>' },
  ConfirmDialog: {
    props: ['show', 'title', 'message', 'confirmText', 'cancelText'],
    emits: ['confirm', 'cancel'],
    template: '<div v-if="show" data-testid="confirm-dialog"><h2>{{ title }}</h2><p>{{ message }}</p><button data-testid="confirm-delete" @click="$emit(\'confirm\')">{{ confirmText }}</button><button data-testid="cancel-delete" @click="$emit(\'cancel\')">{{ cancelText }}</button></div>'
  },
  Icon: true,
  PlatformIcon: true
}

function mountEditor(locale: 'en' | 'zh' = 'en', groupId = 5) {
  return mount(CompositeRoutesEditor, {
    props: { show: true, groupId, groupName: 'Composite team' },
    global: {
      plugins: [createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false })],
      stubs
    }
  })
}

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason?: unknown) => void
  const promise = new Promise<T>((resolvePromise, rejectPromise) => {
    resolve = resolvePromise
    reject = rejectPromise
  })
  return { promise, resolve, reject }
}

function previewResult(source: CompositeRoutePreview['source'], overrides: Partial<CompositeRoutePreview> = {}): CompositeRoutePreview {
  return {
    matched: true,
    rule: null,
    target_platform: 'openai',
    upstream_model: 'upstream-model',
    source,
    ...overrides
  }
}

describe('CompositeRoutesEditor registry behavior', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    mocks.list.mockResolvedValue([route])
    mocks.create.mockResolvedValue(route)
    mocks.update.mockResolvedValue(route)
    mocks.remove.mockResolvedValue({ id: route.id, deleted: true })
    mocks.preview.mockResolvedValue(previewResult('account_model'))
  })

  it.each([
    ['en', 'Endpoint'],
    ['zh', '端点']
  ] as const)('renders registered labels and copy in %s', async (locale, endpointLabel) => {
    const wrapper = mountEditor(locale)
    await flushPromises()

    expect(wrapper.get('[data-testid="composite-preview-endpoint"]').attributes('aria-label')).toBe(endpointLabel)
    expect(wrapper.get('[data-testid="composite-preview-endpoint"]').findAll('option')).toHaveLength(8)
    expect(wrapper.text()).not.toContain('admin.groups.compositeRoutes.')
    expect(wrapper.text()).toContain(locale === 'en' ? 'Route preview' : '路由预览')
    expect(wrapper.get('[data-testid="composite-routes-refresh"]').attributes('aria-label')).toBe(locale === 'en' ? 'Refresh' : '刷新')
    wrapper.unmount()
  })

  it('renders route, account model, detector, and unmatched preview sources accurately', async () => {
    mocks.preview
      .mockResolvedValueOnce(previewResult('route', { rule: route }))
      .mockResolvedValueOnce(previewResult('account_model'))
      .mockResolvedValueOnce(previewResult('detector'))
      .mockResolvedValueOnce(previewResult('none', { matched: false, target_platform: null, upstream_model: null }))
    const wrapper = mountEditor()
    await flushPromises()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('model')

    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-preview-rule"]').text()).toContain('public-alias')
    expect(wrapper.find('[data-testid="composite-preview-no-rule"]').exists()).toBe(false)

    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('Account model')
    expect(wrapper.text()).toContain('OpenAI')
    expect(wrapper.text()).toContain('upstream-model')
    expect(wrapper.find('[data-testid="composite-preview-no-rule"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="composite-preview-rule"]').exists()).toBe(false)

    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-preview-no-rule"]').exists()).toBe(true)

    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-preview-unmatched"]').exists()).toBe(true)
  })

  it('guards Enter from starting a second preview while one is pending', async () => {
    const pending = deferred<CompositeRoutePreview>()
    mocks.preview.mockReturnValue(pending.promise)
    const wrapper = mountEditor()
    await flushPromises()
    const input = wrapper.get('[data-testid="composite-preview-model"]')
    await input.setValue('model')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await input.trigger('keyup.enter')

    expect(mocks.preview).toHaveBeenCalledTimes(1)
    pending.resolve(previewResult('account_model'))
    await flushPromises()
  })

  it('ignores stale list successes and failures after group changes and close', async () => {
    const firstLoad = deferred<CompositeModelRoute[]>()
    const secondLoad = deferred<CompositeModelRoute[]>()
    mocks.list.mockReturnValueOnce(firstLoad.promise).mockReturnValueOnce(secondLoad.promise)
    const wrapper = mountEditor('en', 5)
    await wrapper.setProps({ groupId: 6 })
    secondLoad.resolve([{ ...route, id: 6, public_model: 'new-group-route' }])
    await flushPromises()
    firstLoad.resolve([{ ...route, public_model: 'stale-route' }])
    await flushPromises()
    expect(wrapper.text()).toContain('new-group-route')
    expect(wrapper.text()).not.toContain('stale-route')

    const pendingFailure = deferred<CompositeModelRoute[]>()
    mocks.list.mockReturnValueOnce(pendingFailure.promise)
    await wrapper.get('[data-testid="composite-routes-refresh"]').trigger('click')
    await wrapper.setProps({ show: false })
    pendingFailure.reject(new Error('stale load failure'))
    await flushPromises()
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.text()).not.toContain('stale load failure')
  })

  it('ignores stale preview successes and failures after group changes and close', async () => {
    const firstPreview = deferred<CompositeRoutePreview>()
    const secondPreview = deferred<CompositeRoutePreview>()
    mocks.preview.mockReturnValueOnce(firstPreview.promise).mockReturnValueOnce(secondPreview.promise)
    const wrapper = mountEditor('en', 5)
    await flushPromises()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('model')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await wrapper.setProps({ groupId: 6 })
    await flushPromises()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('new-model')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    secondPreview.resolve(previewResult('route', { rule: route }))
    await flushPromises()
    firstPreview.resolve(previewResult('account_model', { upstream_model: 'stale-preview' }))
    await flushPromises()
    expect(wrapper.text()).toContain('public-alias')
    expect(wrapper.text()).not.toContain('stale-preview')

    const pendingFailure = deferred<CompositeRoutePreview>()
    mocks.preview.mockReturnValueOnce(pendingFailure.promise)
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await wrapper.setProps({ show: false })
    pendingFailure.reject(new Error('stale preview failure'))
    await flushPromises()
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.text()).not.toContain('stale preview failure')
  })

  it('confirms deletion, resets the matching edit form, and reloads routes', async () => {
    mocks.list.mockResolvedValueOnce([route]).mockResolvedValueOnce([])
    const wrapper = mountEditor()
    await flushPromises()
    await wrapper.get('[data-testid="composite-route-edit-2"]').trigger('click')
    expect((wrapper.get('[data-testid="composite-route-public-model"]').element as HTMLInputElement).value).toBe('public-alias')
    await wrapper.get('[data-testid="composite-route-delete-2"]').trigger('click')
    expect(wrapper.get('[data-testid="confirm-dialog"]').exists()).toBe(true)
    await wrapper.get('[data-testid="confirm-delete"]').trigger('click')
    await flushPromises()

    expect(mocks.remove).toHaveBeenCalledWith(5, 2)
    expect(wrapper.get('[data-testid="composite-routes-success"]').text()).toContain('deleted')
    expect((wrapper.get('[data-testid="composite-route-public-model"]').element as HTMLInputElement).value).toBe('')
    expect(mocks.list).toHaveBeenCalledTimes(2)
  })

  it('cancels deletion without calling the delete API', async () => {
    const wrapper = mountEditor()
    await flushPromises()
    await wrapper.get('[data-testid="composite-route-delete-2"]').trigger('click')
    await wrapper.get('[data-testid="cancel-delete"]').trigger('click')

    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false)
    expect(mocks.remove).not.toHaveBeenCalled()
  })

  it('shows server errors and localized fallback errors for load, save, delete, and preview', async () => {
    mocks.list.mockRejectedValueOnce({ message: 'server load failure' })
    const wrapper = mountEditor()
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('server load failure')
    mocks.list.mockResolvedValue([route])
    await wrapper.get('[data-testid="composite-routes-refresh"]').trigger('click')
    await flushPromises()

    mocks.create.mockRejectedValueOnce({ message: 'server save failure' })
    await wrapper.get('[data-testid="composite-route-public-model"]').setValue('new-route')
    await wrapper.get('[data-testid="composite-route-form"]').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('server save failure')

    mocks.remove.mockRejectedValueOnce({ message: 'server delete failure' })
    await wrapper.get('[data-testid="composite-route-delete-2"]').trigger('click')
    await wrapper.get('[data-testid="confirm-delete"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('server delete failure')

    mocks.preview.mockRejectedValueOnce({ message: 'server preview failure' })
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('model')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('server preview failure')

    mocks.create.mockRejectedValueOnce(new Error())
    await wrapper.get('[data-testid="composite-route-public-model"]').setValue('fallback-route')
    await wrapper.get('[data-testid="composite-route-form"]').trigger('submit')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('Failed to save composite route')

    mocks.remove.mockRejectedValueOnce(new Error())
    await wrapper.get('[data-testid="composite-route-delete-2"]').trigger('click')
    await wrapper.get('[data-testid="confirm-delete"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('Failed to delete composite route')

    mocks.preview.mockRejectedValueOnce(new Error())
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('Failed to preview composite route')

    mocks.list.mockRejectedValueOnce(new Error())
    await wrapper.get('[data-testid="composite-routes-refresh"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-routes-error"]').text()).toBe('Failed to load composite routes')
  })
})
