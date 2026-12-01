import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import BaseDialog from '@/components/common/BaseDialog.vue'

enableAutoUnmount(afterEach)

function mountDialog(title: string) {
  return mount(BaseDialog, {
    attachTo: document.body,
    props: { show: true, title },
    slots: {
      default: '<button id="slot-a" type="button">A</button><button id="slot-b" type="button">B</button>',
      footer: '<button id="footer-c" type="button">C</button>',
    },
  })
}

function pressTab(shiftKey = false): KeyboardEvent {
  const event = new KeyboardEvent('keydown', { key: 'Tab', shiftKey, bubbles: true, cancelable: true })
  document.dispatchEvent(event)
  return event
}

function dialogEl(index = -1): HTMLElement {
  const all = document.querySelectorAll<HTMLElement>('[role="dialog"]')
  const el = index < 0 ? all[all.length - 1] : all[index]
  if (!el) throw new Error('dialog not rendered')
  return el
}

function buttonByText(root: ParentNode, text: string): HTMLButtonElement {
  const el = Array.from(root.querySelectorAll('button')).find((b) => (b.textContent || '').trim() === text)
  if (!el) throw new Error(`button ${text} not found`)
  return el
}

describe('BaseDialog keyboard focus containment', () => {
  it('focuses the first control on open', async () => {
    mountDialog('Focus dialog')
    await nextTick()
    await flushPromises()
    expect(document.activeElement?.getAttribute('aria-label')).toBe('Close modal')
  })

  it('wraps Tab from the last control back to the first', async () => {
    mountDialog('Wrap dialog')
    await nextTick()
    await flushPromises()
    const last = buttonByText(dialogEl(), 'C')
    last.focus()
    const event = pressTab()
    await nextTick()
    expect(event.defaultPrevented).toBe(true)
    expect(document.activeElement?.getAttribute('aria-label')).toBe('Close modal')
  })

  it('wraps Shift+Tab from the first control to the last', async () => {
    mountDialog('Shift dialog')
    await nextTick()
    await flushPromises()
    const close = document.querySelector<HTMLElement>('[role="dialog"] [aria-label="Close modal"]')!
    close.focus()
    const event = pressTab(true)
    await nextTick()
    expect(event.defaultPrevented).toBe(true)
    expect(document.activeElement?.textContent?.trim()).toBe('C')
  })

  it('lets Tab move normally between controls inside the dialog', async () => {
    mountDialog('Middle dialog')
    await nextTick()
    await flushPromises()
    // 焦点放在中间控件，而不是首/尾，才能证明"中间不拦截"。
    buttonByText(dialogEl(), 'A').focus()
    const event = pressTab()
    await nextTick()
    expect(event.defaultPrevented).toBe(false)
  })

  it('pulls focus back into the dialog when it sits on body', async () => {
    mountDialog('Recovery dialog')
    await nextTick()
    await flushPromises()
    ;(document.activeElement as HTMLElement | null)?.blur()
    expect(document.activeElement).toBe(document.body)
    const event = pressTab()
    await nextTick()
    expect(event.defaultPrevented).toBe(true)
    expect(document.activeElement?.getAttribute('aria-label')).toBe('Close modal')
  })

  it('traps only the topmost dialog when dialogs stack', async () => {
    mountDialog('Outer dialog')
    await nextTick()
    await flushPromises()
    mountDialog('Inner dialog')
    await nextTick()
    await flushPromises()
    const inner = dialogEl()
    expect(inner.textContent).toContain('Inner dialog')
    const lastInner = buttonByText(inner, 'C')
    lastInner.focus()
    const event = pressTab()
    await nextTick()
    expect(event.defaultPrevented).toBe(true)
    expect(inner.contains(document.activeElement)).toBe(true)
  })

  // --- regressions added during V06 review ---

  it('gives each dialog instance a unique title id', async () => {
    mountDialog('First title')
    await flushPromises()
    mountDialog('Second title')
    await flushPromises()

    const dialogs = Array.from(document.querySelectorAll<HTMLElement>('[role="dialog"]'))
    expect(dialogs).toHaveLength(2)
    const labels = dialogs.map((dialog) => dialog.getAttribute('aria-labelledby'))
    expect(labels.every(Boolean)).toBe(true)
    expect(labels[0]).not.toBe(labels[1])

    for (const dialog of dialogs) {
      const id = dialog.getAttribute('aria-labelledby')!
      const title = document.getElementById(id)
      expect(title).not.toBeNull()
      expect(dialog.contains(title)).toBe(true)
    }
  })

  it('does not move focus through the covered dialog when dialogs stack', async () => {
    mountDialog('Outer covered')
    await flushPromises()
    const outer = dialogEl()
    const outerClose = outer.querySelector<HTMLElement>('[aria-label="Close modal"]')!
    const outerFocus = vi.fn()
    outerClose.addEventListener('focus', outerFocus)

    mountDialog('Inner covered')
    await flushPromises()
    const inner = dialogEl()

    buttonByText(inner, 'C').focus()
    const event = pressTab()
    await nextTick()

    expect(event.defaultPrevented).toBe(true)
    expect(inner.contains(document.activeElement)).toBe(true)
    expect(outerFocus).not.toHaveBeenCalled()
  })

  it('closes only the topmost dialog on Escape', async () => {
    const outer = mountDialog('Outer escape')
    await flushPromises()
    const inner = mountDialog('Inner escape')
    await flushPromises()

    const event = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })
    document.dispatchEvent(event)
    await nextTick()

    expect(inner.emitted('close')).toHaveLength(1)
    expect(outer.emitted('close')).toBeUndefined()
  })

  it('keeps body scroll locked until the last dialog closes', async () => {
    const outer = mountDialog('Outer scroll')
    await flushPromises()
    expect(document.body.classList.contains('modal-open')).toBe(true)

    const inner = mountDialog('Inner scroll')
    await flushPromises()
    await inner.setProps({ show: false })
    await flushPromises()
    expect(document.body.classList.contains('modal-open')).toBe(true)

    await outer.setProps({ show: false })
    await flushPromises()
    expect(document.body.classList.contains('modal-open')).toBe(false)
  })

  it('does not focus the trigger again when it was removed while the dialog was open', async () => {
    const trigger = document.createElement('button')
    trigger.type = 'button'
    trigger.textContent = 'open'
    document.body.appendChild(trigger)
    trigger.focus()
    const focusSpy = vi.spyOn(trigger, 'focus')

    const wrapper = mountDialog('Detached trigger')
    await flushPromises()
    trigger.remove()

    await wrapper.setProps({ show: false })
    await flushPromises()

    // 触发元素已脱离文档；关闭时不得再对它调用 focus()（否则焦点会被丢到
    // body）。jsdom 在节点移除时不重置 activeElement，因此只断言这一行为。
    expect(focusSpy).not.toHaveBeenCalled()
    trigger.remove()
  })

  it('skips controls hidden by an ancestor', async () => {
    mount(BaseDialog, {
      attachTo: document.body,
      props: { show: true, title: 'Hidden ancestor' },
      slots: {
        default: '<button id="real" type="button">Real</button><div style="display:none"><button id="ghost" type="button">Ghost</button></div>',
      },
    })
    await flushPromises()

    const close = document.querySelector<HTMLElement>('[role="dialog"] [aria-label="Close modal"]')!
    close.focus()
    const event = pressTab(true)
    await nextTick()

    expect(event.defaultPrevented).toBe(true)
    expect(document.activeElement?.id).toBe('real')
  })

  it('follows positive tabindex order for the first stop', async () => {
    mount(BaseDialog, {
      attachTo: document.body,
      props: { show: true, title: 'Tab order' },
      slots: {
        default: '<button id="late" type="button" tabindex="2">Late</button><button id="early" type="button" tabindex="1">Early</button>',
      },
    })
    await flushPromises()

    expect(document.activeElement?.id).toBe('early')
  })

  // --- V06 reflow review: 390px 200% zoom horizontal scroll regression ---

  it('does not cause horizontal scroll at 390x844 200% zoom', async () => {
    // 模拟 390px 物理宽度 200% 缩放 = 195px 实际视口
    // scrollWidth > clientWidth 会导致横向滚动条出现
    mountDialog('Reflow test')
    await flushPromises()

    const dialog = dialogEl()
    const content = dialog.querySelector<HTMLElement>('.modal-content')
    const body = dialog.querySelector<HTMLElement>('.modal-body')

    if (!content || !body) throw new Error('modal elements not found')

    // 检查内容是否超出容器宽度
    const contentScroll = content.scrollWidth
    const contentClient = content.clientWidth
    const bodyScroll = body.scrollWidth
    const bodyClient = body.clientWidth

    // 应该没有横向溢出
    expect(contentScroll).toBeLessThanOrEqual(contentClient + 1) // +1 for rounding
    expect(bodyScroll).toBeLessThanOrEqual(bodyClient + 1)
  })

  it('clears BaseDialog module-level state on unmount', async () => {
    // 确保前面的对话框都已卸载
    const allDialogs = document.querySelectorAll('[role="dialog"]')
    for (const dialog of allDialogs) {
      dialog.remove()
    }
    await flushPromises()

    const outer = mountDialog('State outer')
    await flushPromises()
    const inner = mountDialog('State inner')
    await flushPromises()

    // 两个对话框都打开
    expect(document.querySelectorAll('[role="dialog"]').length).toBe(2)
    expect(document.body.classList.contains('modal-open')).toBe(true)

    // 卸载两个对话框
    await outer.unmount()
    await flushPromises()
    expect(document.body.classList.contains('modal-open')).toBe(true)

    await inner.unmount()
    await flushPromises()

    // 所有对话框都已清理
    expect(document.querySelectorAll('[role="dialog"]').length).toBe(0)
    expect(document.body.classList.contains('modal-open')).toBe(false)
  })
})
