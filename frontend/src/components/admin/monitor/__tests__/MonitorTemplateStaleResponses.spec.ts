import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import { defineComponent, nextTick } from 'vue'

// 模板关联监控错误/列表与模板管理器列表：旧响应不得落地（V09-AC139）。

const { listAssociatedMonitors, listTemplates, showError } = vi.hoisted(() => ({
  listAssociatedMonitors: vi.fn(),
  listTemplates: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    channelMonitorTemplate: {
      listAssociatedMonitors: (...args: unknown[]) => listAssociatedMonitors(...args),
      list: (...args: unknown[]) => listTemplates(...args),
      applyToMonitors: vi.fn(),
    },
  },
}))

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (err: unknown) => void
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej })
  return { promise, resolve, reject }
}

const BaseDialogStub = defineComponent({
  props: ['show', 'title'],
  emits: ['close'],
  template: '<div class="base-dialog"><slot /></div>',
})

const wrappers: ReturnType<typeof shallowMount>[] = []

afterEach(() => {
  wrappers.splice(0).forEach(w => w.unmount())
  listAssociatedMonitors.mockReset()
  listTemplates.mockReset()
  showError.mockReset()
  vi.restoreAllMocks()
})

function mountDialog(component: unknown, props: Record<string, unknown>) {
  const wrapper = shallowMount(component as never, {
    props,
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        ConfirmDialog: true,
        Icon: true,
        MonitorAdvancedRequestConfig: true,
        MonitorTemplateApplyPickerDialog: true,
      },
    },
  })
  wrappers.push(wrapper)
  return wrapper
}

describe('MonitorTemplateApplyPickerDialog stale responses', () => {
  async function mountPicker(templateId: number) {
    const { default: Dialog } = await import('../MonitorTemplateApplyPickerDialog.vue')
    return mountDialog(Dialog, { show: true, templateId, templateName: 'fixture template' })
  }

  it('ignores a late response for the previous template', async () => {
    const first = deferred<{ items: Array<{ id: number; name: string }> }>()
    const second = deferred<{ items: Array<{ id: number; name: string }> }>()
    listAssociatedMonitors.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)

    const wrapper = await mountPicker(1)
    await flushPromises()

    await wrapper.setProps({ templateId: 2 })
    await flushPromises()

    second.resolve({ items: [{ id: 20, name: 'monitor-b' }] })
    await flushPromises()

    first.resolve({ items: [{ id: 10, name: 'monitor-a' }] })
    await flushPromises()
    await nextTick()

    expect(wrapper.text()).toContain('monitor-b')
    expect(wrapper.text()).not.toContain('monitor-a')
  })

  it('does not surface an error from a stale request', async () => {
    const first = deferred<{ items: Array<{ id: number; name: string }> }>()
    const second = deferred<{ items: Array<{ id: number; name: string }> }>()
    listAssociatedMonitors.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise)

    const wrapper = await mountPicker(1)
    await flushPromises()

    await wrapper.setProps({ templateId: 2 })
    await flushPromises()

    second.resolve({ items: [{ id: 20, name: 'monitor-b' }] })
    await flushPromises()

    first.reject(new Error('stale failure'))
    await flushPromises()
    await nextTick()

    expect(showError).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('monitor-b')
  })
})

describe('MonitorTemplateManagerDialog stale list responses', () => {
  async function mountManager() {
    const { default: Dialog } = await import('../MonitorTemplateManagerDialog.vue')
    return mountDialog(Dialog, { show: true })
  }

  it('ignores a list response that arrives after the dialog was closed', async () => {
    const pending = deferred<{ items: Array<{ id: number; name: string; provider: string }> }>()
    listTemplates.mockReturnValueOnce(pending.promise)

    const wrapper = await mountManager()
    await flushPromises()

    await wrapper.setProps({ show: false })
    await flushPromises()

    pending.resolve({ items: [{ id: 1, name: 'stale-template', provider: 'anthropic' }] })
    await flushPromises()
    await nextTick()

    expect(wrapper.text()).not.toContain('stale-template')
  })

  it('ignores an error from a list request that was superseded by close', async () => {
    const pending = deferred<{ items: Array<{ id: number; name: string; provider: string }> }>()
    listTemplates.mockReturnValueOnce(pending.promise)

    const wrapper = await mountManager()
    await flushPromises()

    await wrapper.setProps({ show: false })
    await flushPromises()

    pending.reject(new Error('stale list failure'))
    await flushPromises()
    await nextTick()

    expect(showError).not.toHaveBeenCalled()
  })
})