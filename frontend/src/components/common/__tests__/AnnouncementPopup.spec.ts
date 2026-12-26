import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import AnnouncementPopup from '../AnnouncementPopup.vue'
import { useAnnouncementStore } from '@/stores/announcements'
import type { UserAnnouncement } from '@/types'

vi.mock('@/api', () => ({
  announcementsAPI: {
    list: vi.fn(),
    markRead: vi.fn().mockResolvedValue(undefined),
  },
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
  beforeEach(() => {
    setActivePinia(createPinia())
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

    const wrapper = mount(AnnouncementPopup, {
      global: {
        stubs: {
          Teleport: true,
          Transition: true,
        },
      },
    })

    const contentEl = wrapper.find('.announcement-content')
    expect(contentEl.exists()).toBe(true)
    expect(contentEl.html()).toContain('<li>alpha</li>')
    expect(contentEl.html()).toContain('https://example.com/a.png')
    expect(contentEl.html()).toContain('const x = 1')
  })
})
