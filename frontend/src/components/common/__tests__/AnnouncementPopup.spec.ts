import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { defineComponent, nextTick, ref } from 'vue'
import AnnouncementPopup from '../AnnouncementPopup.vue'
import BaseDialog from '../BaseDialog.vue'
import { useAnnouncementStore } from '@/stores/announcements'
import type { UserAnnouncement } from '@/types'

const { markReadMock, showErrorMock } = vi.hoisted(() => ({
  markReadMock: vi.fn(),
  showErrorMock: vi.fn(),
}))

vi.mock('@/api', () => ({
  announcementsAPI: {
    list: vi.fn(),
    markRead: markReadMock,
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
  }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

describe('AnnouncementPopup', () => {
  let wrappers: VueWrapper[] = []
  const track = <T extends VueWrapper>(wrapper: T): T => {
    wrappers.push(wrapper)
    return wrapper
  }

  beforeEach(() => {
    setActivePinia(createPinia())
    markReadMock.mockReset()
    showErrorMock.mockReset()
    markReadMock.mockResolvedValue(undefined)
    document.body.style.overflow = ''
  })

  afterEach(() => {
    wrappers.forEach((wrapper) => wrapper.unmount())
    wrappers = []
    document.body.style.overflow = ''
  })

  it('renders markdown and local rich-text content inside shared announcement-content wrapper', () => {
    const store = useAnnouncementStore()
    store.currentPopup = {
      id: 42,
      title: 'Release Notice',
      content: '<!-- sub2api:announcement-content html -->\n<ul><li>alpha</li></ul><p><img src="https://example.com/a.png" alt="a" /></p><pre><code>const x = 1</code></pre>',
      notify_mode: 'popup',
      read_at: null,
      created_at: '2026-01-01T00:00:00Z',
    } as UserAnnouncement

    const wrapper = track(mount(AnnouncementPopup, {
      global: {
        stubs: {
          Teleport: true,
          Transition: true,
        },
      },
    }))

    const contentEl = wrapper.find('.announcement-content')
    expect(contentEl.exists()).toBe(true)
    expect(contentEl.html()).toContain('<li>alpha</li>')
    expect(contentEl.html()).toContain('https://example.com/a.png')
    expect(contentEl.html()).toContain('const x = 1')
  })

  it('shows error feedback and keeps announcement unread when dismissPopup markRead fails', async () => {
    const store = useAnnouncementStore()
    const ann = {
      id: 77,
      title: 'Important',
      content: 'Body',
      notify_mode: 'popup',
      read_at: null,
      created_at: '2026-01-01T00:00:00Z',
    } as UserAnnouncement
    store.announcements = [ann]
    store.currentPopup = ann
    markReadMock.mockRejectedValueOnce(new Error('server error'))

    const wrapper = track(mount(AnnouncementPopup, {
      global: {
        stubs: {
          Teleport: true,
          Transition: true,
        },
      },
    }))

    await wrapper.get('[data-testid="announcement-popup-dismiss"]').trigger('click')
    await Promise.resolve()
    await Promise.resolve()

    expect(showErrorMock).toHaveBeenCalledWith('common.unknownError')
    expect(store.announcements[0].read_at).toBeNull()
    expect(store.unreadCount).toBe(1)
  })

  it('renders sanitized draft content in preview mode without calling dismissPopup', async () => {
    const store = useAnnouncementStore()
    const dismissSpy = vi.spyOn(store, 'dismissPopup')

    const wrapper = track(mount(AnnouncementPopup, {
      props: {
        preview: true,
        announcement: {
          title: 'Draft Notice',
          content: '<!-- sub2api:announcement-content html -->\n<p>Hello <strong>World</strong></p><script>alert(1)</script>',
          created_at: '2026-06-01T00:00:00Z',
        },
      },
      global: { stubs: { Teleport: true, Transition: false } },
    }))

    expect(wrapper.text()).toContain('Draft Notice')
    expect(wrapper.text()).toContain('Hello World')
    expect(wrapper.html()).not.toContain('<script')
    expect(wrapper.get('[data-testid="announcement-popup-dismiss"]').text()).toContain('common.close')

    await wrapper.get('[data-testid="announcement-popup-dismiss"]').trigger('click')

    expect(dismissSpy).not.toHaveBeenCalled()
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('restores only its own body overflow lock so stacked dialogs remain locked', async () => {
    document.body.style.overflow = 'hidden'
    const wrapper = track(mount(AnnouncementPopup, {
      props: {
        preview: true,
        announcement: {
          title: 'Stacked Preview',
          content: 'Preview body',
          created_at: '2026-06-01T00:00:00Z',
        },
      },
      global: { stubs: { Teleport: true, Transition: false } },
    }))

    expect(document.body.style.overflow).toBe('hidden')
    await wrapper.setProps({ announcement: null })
    expect(document.body.style.overflow).toBe('hidden')

    wrapper.unmount()
    expect(document.body.style.overflow).toBe('hidden')
  })

  it('sets and restores empty body overflow when preview opens from unlocked state', async () => {
    document.body.style.overflow = ''
    const wrapper = track(mount(AnnouncementPopup, {
      props: {
        preview: true,
        announcement: {
          title: 'Unlocked Preview',
          content: 'Body',
          created_at: '2026-06-01T00:00:00Z',
        },
      },
      global: { stubs: { Teleport: true, Transition: false } },
    }))

    expect(document.body.style.overflow).toBe('hidden')
    await wrapper.setProps({ announcement: null })
    expect(document.body.style.overflow).toBe('')
  })

  it('keeps normal mode calling dismissPopup', async () => {
    const store = useAnnouncementStore()
    const dismissSpy = vi.spyOn(store, 'dismissPopup').mockResolvedValue(true)
    store.currentPopup = {
      id: 9,
      title: 'Live Notice',
      content: 'Live body',
      notify_mode: 'popup',
      read_at: null,
      created_at: '2026-06-01T00:00:00Z',
    } as UserAnnouncement

    const wrapper = track(mount(AnnouncementPopup, {
      global: { stubs: { Teleport: true, Transition: false } },
    }))

    expect(wrapper.text()).toContain('Live Notice')
    expect(wrapper.get('[data-testid="announcement-popup-dismiss"]').text()).toContain('announcements.markRead')

    await wrapper.get('[data-testid="announcement-popup-dismiss"]').trigger('click')
    expect(dismissSpy).toHaveBeenCalledTimes(1)
  })

  it('closes only preview on Escape when stacked over a real BaseDialog and restores focus', async () => {
    const parentClosed = vi.fn()
    const Host = defineComponent({
      components: { BaseDialog, AnnouncementPopup },
      setup() {
        const preview = ref<null | { title: string; content: string; created_at: string }>(null)
        const openPreview = () => {
          preview.value = {
            title: 'Draft Preview',
            content: 'Preview content',
            created_at: '2026-06-01T00:00:00Z',
          }
        }
        return { preview, openPreview, parentClosed }
      },
      template: `
        <div>
          <BaseDialog :show="true" title="Edit" :close-on-escape="!preview" @close="parentClosed">
            <button data-test="open-preview" @click="openPreview">Preview</button>
          </BaseDialog>
          <AnnouncementPopup :announcement="preview" :preview="true" @close="preview = null" />
        </div>
      `,
    })

    const wrapper = track(mount(Host, {
      attachTo: document.body,
      global: { stubs: { Teleport: false, Transition: false, Icon: true } },
    }))

    await nextTick()
    const trigger = document.body.querySelector('[data-test="open-preview"]') as HTMLButtonElement
    expect(trigger).toBeTruthy()
    trigger.focus()
    expect(document.activeElement).toBe(trigger)

    trigger.click()
    await nextTick()
    const dismissBtn = document.body.querySelector('[data-testid="announcement-popup-dismiss"]') as HTMLButtonElement
    expect(dismissBtn).toBeTruthy()

    document.activeElement?.dispatchEvent(
      new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true })
    )
    await nextTick()
    expect(wrapper.findComponent(AnnouncementPopup).emitted('close')).toHaveLength(1)
    expect(parentClosed).not.toHaveBeenCalled()
    expect(document.activeElement).toBe(trigger)
  })
})
