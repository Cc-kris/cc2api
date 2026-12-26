import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent, nextTick, reactive, ref } from 'vue'
import AnnouncementPopup from '../AnnouncementPopup.vue'
import BaseDialog from '../BaseDialog.vue'

const { dismissPopup, storeState } = vi.hoisted(() => ({
  dismissPopup: vi.fn(),
  storeState: {
    currentPopup: null as null | { id: number; title: string; content: string; created_at: string }
  }
}))

vi.mock('@/stores/announcements', () => ({
  useAnnouncementStore: () => ({
    get currentPopup() {
      return storeState.currentPopup
    },
    dismissPopup
  })
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key
    })
  }
})

describe('AnnouncementPopup', () => {
  let wrappers: VueWrapper[] = []
  const track = <T extends VueWrapper>(wrapper: T): T => {
    wrappers.push(wrapper)
    return wrapper
  }

  beforeEach(() => {
    dismissPopup.mockReset()
    storeState.currentPopup = null
    document.body.style.overflow = ''
  })

  afterEach(() => {
    wrappers.forEach((wrapper) => wrapper.unmount())
    wrappers = []
    document.body.style.overflow = ''
  })

  it('renders sanitized draft content in preview mode without calling dismissPopup', async () => {
    const wrapper = track(mount(AnnouncementPopup, {
      props: {
        preview: true,
        announcement: {
          title: 'Draft Notice',
          content: '<!-- sub2api:announcement-content html -->\n<p>Hello <strong>World</strong></p><script>alert(1)</script>',
          created_at: '2026-06-01T00:00:00Z'
        }
      },
      global: { stubs: { Teleport: true, Transition: false } }
    }))

    expect(wrapper.text()).toContain('Draft Notice')
    expect(wrapper.text()).toContain('Hello World')
    expect(wrapper.html()).not.toContain('<script')
    expect(wrapper.get('[data-testid="announcement-popup-dismiss"]').text()).toContain('common.close')

    await wrapper.get('[data-testid="announcement-popup-dismiss"]').trigger('click')

    expect(dismissPopup).not.toHaveBeenCalled()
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
          created_at: '2026-06-01T00:00:00Z'
        }
      },
      global: { stubs: { Teleport: true, Transition: false } }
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
          created_at: '2026-06-01T00:00:00Z'
        }
      },
      global: { stubs: { Teleport: true, Transition: false } }
    }))

    expect(document.body.style.overflow).toBe('hidden')
    await wrapper.setProps({ announcement: null })
    expect(document.body.style.overflow).toBe('')
  })

  it('keeps normal mode calling dismissPopup', async () => {
    storeState.currentPopup = reactive({
      id: 9,
      title: 'Live Notice',
      content: 'Live body',
      created_at: '2026-06-01T00:00:00Z'
    })

    const wrapper = track(mount(AnnouncementPopup, {
      global: { stubs: { Teleport: true, Transition: false } }
    }))

    expect(wrapper.text()).toContain('Live Notice')
    expect(wrapper.get('[data-testid="announcement-popup-dismiss"]').text()).toContain('announcements.markRead')

    await wrapper.get('[data-testid="announcement-popup-dismiss"]').trigger('click')
    expect(dismissPopup).toHaveBeenCalledTimes(1)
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
            created_at: '2026-06-01T00:00:00Z'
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
      `
    })

    const wrapper = track(mount(Host, {
      attachTo: document.body,
      global: { stubs: { Teleport: false, Transition: false, Icon: true } }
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
