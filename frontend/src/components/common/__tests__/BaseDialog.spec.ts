import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import BaseDialog from '../BaseDialog.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key })
}))

describe('BaseDialog', () => {
  afterEach(() => {
    document.body.innerHTML = ''
    document.body.classList.remove('modal-open')
  })

  it('resets body scroll position when reopened', async () => {
    const wrapper = mount(BaseDialog, {
      attachTo: document.body,
      props: { show: false, title: 'Details' },
      slots: { default: '<div style="height: 2000px">content</div>' },
      global: { stubs: { Icon: true } }
    })

    await wrapper.setProps({ show: true })
    await nextTick()
    const body = document.body.querySelector<HTMLElement>('.modal-body')
    expect(body).not.toBeNull()
    body!.scrollTop = 480

    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await nextTick()

    expect(document.body.querySelector<HTMLElement>('.modal-body')?.scrollTop).toBe(0)
    wrapper.unmount()
  })

  it('assigns unique aria-labelledby title IDs across simultaneous dialogs', async () => {
    const first = mount(BaseDialog, { props: { show: true, title: 'Edit account' }, global: { stubs: { Icon: true } } })
    const second = mount(BaseDialog, { props: { show: true, title: 'Confirm deletion' }, global: { stubs: { Icon: true } } })
    await nextTick()
    const dialogs = Array.from(document.body.querySelectorAll('[role="dialog"]'))
    expect(dialogs).toHaveLength(2)
    const titles = dialogs.map((d) => document.getElementById(d.getAttribute('aria-labelledby')!)?.textContent)
    expect(titles).toEqual(['Edit account', 'Confirm deletion'])
    first.unmount()
    second.unmount()
  })

  it('keeps body scroll locked until all stacked dialogs close', async () => {
    const first = mount(BaseDialog, { props: { show: true, title: 'First' }, global: { stubs: { Icon: true } } })
    const second = mount(BaseDialog, { props: { show: true, title: 'Second' }, global: { stubs: { Icon: true } } })
    const hidden = mount(BaseDialog, { props: { show: false, title: 'Hidden' }, global: { stubs: { Icon: true } } })
    await nextTick()
    expect(document.body.classList.contains('modal-open')).toBe(true)
    hidden.unmount()
    expect(document.body.classList.contains('modal-open')).toBe(true)
    await second.setProps({ show: false })
    expect(document.body.classList.contains('modal-open')).toBe(true)
    await first.setProps({ show: false })
    expect(document.body.classList.contains('modal-open')).toBe(false)
    first.unmount()
    second.unmount()
  })
})
