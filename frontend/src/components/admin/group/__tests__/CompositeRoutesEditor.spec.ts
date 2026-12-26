import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { CompositeModelRoute, CompositeRoutePreview } from '@/types'
import en from '@/i18n/locales/en'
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

async function mountEditor() {
  const wrapper = mount(CompositeRoutesEditor, {
    props: { show: true, groupId: 5, groupName: 'Composite team' },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', messages: { en }, missingWarn: false })],
      stubs: {
        BaseDialog: { props: ['show', 'title'], template: '<div v-if="show"><h2>{{ title }}</h2><slot /><slot name="footer" /></div>' },
        ConfirmDialog: { props: ['show'], emits: ['confirm', 'cancel'], template: '<div v-if="show" data-testid="confirm-dialog"><button data-testid="confirm-delete" @click="$emit(\'confirm\')" /></div>' },
        Icon: true,
        PlatformIcon: true
      }
    }
  })
  await flushPromises()
  return wrapper
}

describe('CompositeRoutesEditor', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    mocks.list.mockResolvedValue([route])
    mocks.create.mockResolvedValue(route)
    mocks.update.mockResolvedValue(route)
    mocks.remove.mockResolvedValue({ id: route.id, deleted: true })
  })

  it('loads and renders composite routes with their endpoint and priority', async () => {
    const wrapper = await mountEditor()
    expect(mocks.list).toHaveBeenCalledWith(5)
    expect(wrapper.get('[data-route-id="2"]').text()).toContain('public-alias')
    expect(wrapper.get('[data-route-id="2"]').text()).toContain('10')
    expect(wrapper.get('[data-testid="composite-route-enabled-2"]').attributes('aria-checked')).toBe('true')
  })

  it('validates required form fields before sending a create request', async () => {
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-route-public-model"]').setValue('   ')
    await wrapper.get('[data-testid="composite-route-form"]').trigger('submit')

    expect(wrapper.get('[data-testid="composite-route-error-public-model"]').text()).toContain('required')
    expect(mocks.create).not.toHaveBeenCalled()
  })

  it('creates a valid route using the management API contract', async () => {
    const savedRoute = { ...route, id: 3, public_model: 'team-alias', priority: 0, enabled: false }
    mocks.create.mockResolvedValue(savedRoute)
    mocks.list.mockResolvedValueOnce([route]).mockResolvedValueOnce([route, savedRoute])
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('x'.repeat(201))
    await wrapper.get('[data-testid="composite-preview-model"]').trigger('keyup.enter')
    expect(wrapper.find('[data-testid="composite-preview-error"]').exists()).toBe(true)
    await wrapper.get('[data-testid="composite-route-public-model"]').setValue(' team-alias ')
    await wrapper.get('[data-testid="composite-route-priority"]').setValue('0')
    await wrapper.get('[data-testid="composite-route-enabled"]').setValue(false)
    await wrapper.get('[data-testid="composite-route-form"]').trigger('submit')
    await flushPromises()

    expect(mocks.create).toHaveBeenCalledWith(5, {
      public_model: 'team-alias',
      match_type: 'exact',
      target_platform: 'openai',
      upstream_model: '',
      endpoint: 'any',
      priority: 0,
      enabled: false,
      notes: ''
    })
    expect(wrapper.get('[data-testid="composite-routes-success"]').text()).toContain('created')
    expect(wrapper.find('[data-testid="composite-preview-error"]').exists()).toBe(false)
  })

  it('updates a route and toggles enabled with a one-field partial update', async () => {
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-route-edit-2"]').trigger('click')
    await wrapper.get('[data-testid="composite-route-public-model"]').setValue('renamed-alias')
    await wrapper.get('[data-testid="composite-route-form"]').trigger('submit')
    await flushPromises()

    expect(mocks.update).toHaveBeenNthCalledWith(1, 5, 2, expect.objectContaining({ public_model: 'renamed-alias' }))
    await wrapper.get('[data-testid="composite-route-enabled-2"]').trigger('click')
    await flushPromises()
    expect(mocks.update).toHaveBeenNthCalledWith(2, 5, 2, { enabled: false })
  })

  it('clears route preview after save, enable changes, and deletion', async () => {
    const wrapper = await mountEditor()
    mocks.preview.mockResolvedValue({ matched: true, rule: route, target_platform: 'openai', upstream_model: 'gpt-5.4', source: 'route' })
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('gpt-5')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="composite-preview-result"]').exists()).toBe(true)

    await wrapper.get('[data-testid="composite-route-edit-2"]').trigger('click')
    await wrapper.get('[data-testid="composite-route-form"]').trigger('submit')
    await flushPromises()
    expect(wrapper.find('[data-testid="composite-preview-result"]').exists()).toBe(false)

    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="composite-route-enabled-2"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="composite-preview-result"]').exists()).toBe(false)

    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="composite-route-delete-2"]').trigger('click')
    await wrapper.get('[data-testid="confirm-delete"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="composite-preview-result"]').exists()).toBe(false)
  })

  it('explains prefix matching as a raw prefix without glob syntax', async () => {
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-route-match-type"]').setValue('prefix')
    expect(wrapper.get('[data-testid="composite-route-prefix-hint"]').text()).toContain('gpt-5, not gpt-5*')
  })

  it('renders the exact rule returned by preview when an exact and prefix rule share a model', async () => {
    const exact = { ...route, id: 3, match_type: 'exact' as const, upstream_model: 'exact-upstream' }
    mocks.list.mockResolvedValue([route, exact])
    mocks.preview.mockResolvedValue({ matched: true, rule: exact, target_platform: 'openai', upstream_model: exact.upstream_model, source: 'route' })
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue(route.public_model)
    await wrapper.get('[data-testid="composite-preview-endpoint"]').setValue('responses')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()

    expect(mocks.preview).toHaveBeenCalledWith(5, { model: route.public_model, endpoint: 'responses' })
    const result = wrapper.get('[data-testid="composite-preview-result"]')
    expect(result.text()).toContain('Explicit route')
    expect(result.text()).toContain(exact.upstream_model)
    expect(result.get('[data-testid="composite-preview-rule"]').text()).toContain('(Exact)')
  })

  it('discards a pending preview after a route changes and clears validation on reopening', async () => {
    let resolvePreview!: (result: CompositeRoutePreview) => void
    mocks.preview.mockImplementationOnce(() => new Promise<CompositeRoutePreview>((resolve) => { resolvePreview = resolve }))
    const wrapper = await mountEditor()
    const model = '[data-testid="composite-preview-model"]'
    await wrapper.get(model).setValue('public-alias')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await wrapper.get('[data-testid="composite-route-enabled-2"]').trigger('click')
    await flushPromises()
    resolvePreview({ matched: true, rule: route, target_platform: 'openai', upstream_model: 'gpt-5.4', source: 'route' })
    await flushPromises()

    expect(wrapper.find('[data-testid="composite-preview-result"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="composite-preview-run"]').attributes('disabled')).toBeUndefined()
    await wrapper.get(model).setValue('x'.repeat(201))
    await flushPromises()
    await wrapper.get(model).trigger('keyup.enter')
    expect(wrapper.find('[data-testid="composite-preview-error"]').exists()).toBe(true)
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, groupId: 6 })
    await flushPromises()
    expect(wrapper.find('[data-testid="composite-preview-error"]').exists()).toBe(false)
    expect(wrapper.get<HTMLInputElement>(model).element.value).toBe('')
  })

  it('renders detector hits and null-rule misses safely in preview results', async () => {
    const detectorHit: CompositeRoutePreview = {
      matched: true,
      rule: null,
      target_platform: 'openai',
      upstream_model: 'gpt-5.4',
      source: 'detector'
    }
    const noMatch: CompositeRoutePreview = {
      matched: false,
      rule: null,
      target_platform: null,
      upstream_model: null,
      source: 'none'
    }
    mocks.preview.mockResolvedValueOnce(detectorHit).mockResolvedValueOnce(noMatch)
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('gpt-5.4')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-testid="composite-preview-result"]').attributes('data-matched')).toBe('true')
    expect(wrapper.get('[data-testid="composite-preview-no-rule"]').text()).toContain('no explicit route rule')
    expect(wrapper.find('[data-testid="composite-preview-rule"]').exists()).toBe(false)

    await wrapper.get('[data-testid="composite-preview-model"]').setValue('unknown')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-preview-result"]').attributes('data-matched')).toBe('false')
    expect(wrapper.get('[data-testid="composite-preview-unmatched"]').exists()).toBe(true)
  })

  it.each([
    { source: 'ambiguity', ambiguous: true, candidate_platforms: ['kimi', 'openai'], labels: ['Kimi', 'OpenAI'] },
    { source: 'ambiguity', ambiguous: undefined, candidate_platforms: ['kimi', 'new-platform'], labels: ['Kimi', 'new-platform'] },
    { source: 'none', ambiguous: true, candidate_platforms: ['kimi', 'openai'], labels: ['Kimi', 'OpenAI'] }
  ])('shows candidate platforms for source=$source and ambiguous=$ambiguous', async ({ labels, ...fields }) => {
    const preview: CompositeRoutePreview = {
      matched: false, rule: null, target_platform: null, upstream_model: null, ...fields
    }
    mocks.preview.mockResolvedValueOnce(preview)
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('shared-model')
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')
    await flushPromises()

    const result = wrapper.get('[data-testid="composite-preview-result"]')
    const messages = en.admin.groups.compositeRoutes
    expect(result.attributes('data-ambiguous')).toBe('true')
    expect(result.text()).toContain(messages.sources.ambiguity)
    expect(result.text()).toContain(messages.ambiguityHint)
    expect(result.text()).toContain(messages.candidatePlatforms)
    expect(result.findAll('li').map(item => item.text())).toEqual(labels)
    expect(result.find('[data-testid="composite-preview-unmatched"]').exists()).toBe(false)
    expect(result.text()).not.toContain(messages.unmatchedHint)
    expect(result.text()).not.toContain(messages.notMatched)
  })

  it.each([
    ['model', 'new-model'],
    ['endpoint', 'responses']
  ])('clears the result when only the preview %s changes until the next preview', async (field, value) => {
    mocks.preview.mockResolvedValue({ matched: true, rule: route, target_platform: 'openai', upstream_model: 'gpt-5.4', source: 'route' })
    const wrapper = await mountEditor()
    const result = '[data-testid="composite-preview-result"]'
    const run = wrapper.get('[data-testid="composite-preview-run"]')
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('model')
    await run.trigger('click')
    await flushPromises()
    expect(wrapper.get(result).text()).toContain('gpt-5.4')

    await wrapper.get(`[data-testid="composite-preview-${field}"]`).setValue(value)
    expect(wrapper.find(result).exists()).toBe(false)
    expect(mocks.preview).toHaveBeenCalledTimes(1)
    await run.trigger('click')
    await flushPromises()
    expect(mocks.preview).toHaveBeenLastCalledWith(5, { model: 'model', endpoint: 'any', [field]: value })
    expect(wrapper.get(result).text()).toContain('gpt-5.4')
  })

  it('allows a new preview after an input change and ignores the previous response', async () => {
    let resolvePreview!: (result: CompositeRoutePreview) => void
    mocks.preview.mockReturnValueOnce(new Promise<CompositeRoutePreview>(resolve => { resolvePreview = resolve }))
      .mockResolvedValueOnce({ matched: false, rule: null, target_platform: null, upstream_model: null, source: 'none' })
    const wrapper = await mountEditor()
    const model = wrapper.get('[data-testid="composite-preview-model"]')
    await model.setValue('old-model')
    await model.trigger('keyup.enter')
    await model.setValue('new-model')
    expect(wrapper.get('[data-testid="composite-preview-run"]').attributes('disabled')).toBeUndefined()
    await model.trigger('keyup.enter')
    await flushPromises()
    resolvePreview({ matched: true, rule: route, target_platform: 'openai', upstream_model: 'stale', source: 'route' })
    await flushPromises()
    expect(wrapper.get('[data-testid="composite-preview-unmatched"]').exists()).toBe(true)
  })

  it('clears preview errors on input changes while preserving route errors', async () => {
    mocks.preview.mockRejectedValueOnce({ message: 'preview failed' })
    mocks.update.mockRejectedValueOnce({ message: 'update failed' })
    const wrapper = await mountEditor()
    const model = wrapper.get('[data-testid="composite-preview-model"]')
    await model.trigger('keyup.enter')
    expect(wrapper.find('[data-testid="composite-preview-error"]').exists()).toBe(true)
    await model.setValue('model')
    expect(wrapper.find('[data-testid="composite-preview-error"]').exists()).toBe(false)
    await model.trigger('keyup.enter')
    await flushPromises()
    expect(wrapper.text()).toContain('preview failed')
    await wrapper.get('[data-testid="composite-preview-endpoint"]').setValue('responses')
    expect(wrapper.text()).not.toContain('preview failed')

    await wrapper.get('[data-testid="composite-route-enabled-2"]').trigger('click')
    await flushPromises()
    await model.setValue('another-model')
    expect(wrapper.text()).toContain('update failed')
  })

  it('rejects a too-long preview model without calling the API', async () => {
    const wrapper = await mountEditor()
    await wrapper.get('[data-testid="composite-preview-model"]').setValue('x'.repeat(201))
    await wrapper.get('[data-testid="composite-preview-run"]').trigger('click')

    expect(wrapper.get('[data-testid="composite-preview-error"]').exists()).toBe(true)
    expect(mocks.preview).not.toHaveBeenCalled()
  })
})
