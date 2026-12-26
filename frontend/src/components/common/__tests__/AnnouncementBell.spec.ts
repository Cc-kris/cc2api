import { describe, expect, it, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import AnnouncementBell from '../AnnouncementBell.vue'
import { useAnnouncementStore } from '@/stores/announcements'
import type { UserAnnouncement } from '@/types'

const { markReadMock, listMock, showErrorMock, showSuccessMock } = vi.hoisted(() => ({
  markReadMock: vi.fn(),
  listMock: vi.fn(),
  showErrorMock: vi.fn(),
  showSuccessMock: vi.fn(),
}))

vi.mock('@/api', () => ({
  announcementsAPI: {
    list: listMock,
    markRead: markReadMock,
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showSuccess: showSuccessMock,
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

function makeAnnouncement(id: number, overrides: Partial<UserAnnouncement> = {}): UserAnnouncement {
  return {
    id,
    title: `Announcement ${id}`,
    content: '<p>Hello <strong>world</strong></p>',
    notify_mode: 'silent',
    read_at: null,
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  } as UserAnnouncement
}

describe('AnnouncementBell', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    markReadMock.mockReset()
    listMock.mockReset()
    showErrorMock.mockReset()
    showSuccessMock.mockReset()
  })

  it('does not mark as read, preserves unreadCount, and shows error when markRead fails', async () => {
    const store = useAnnouncementStore()
    store.announcements = [makeAnnouncement(1), makeAnnouncement(2)]
    markReadMock.mockRejectedValueOnce(new Error('network error'))

    const wrapper = mount(AnnouncementBell, {
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
          Transition: true,
        },
      },
    })

    const setupState = (wrapper.vm as any).$?.setupState
    setupState.openDetail(store.announcements[0])
    await flushPromises()

    expect(showErrorMock).toHaveBeenCalledWith('common.unknownError')
    expect(store.announcements[0].read_at).toBeNull()
    expect(store.unreadCount).toBe(2)
  })

  it('keeps detail modal open and omits success toast when markAsReadAndClose fails', async () => {
    const store = useAnnouncementStore()
    store.announcements = [makeAnnouncement(1)]
    markReadMock.mockRejectedValueOnce(new Error('server error'))

    const wrapper = mount(AnnouncementBell, {
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
          Transition: true,
        },
      },
    })

    const setupState = (wrapper.vm as any).$?.setupState
    setupState.selectedAnnouncement = store.announcements[0]
    setupState.detailModalOpen = true
    await setupState.markAsReadAndClose(1)

    expect(setupState.detailModalOpen).toBe(true)
    expect(showSuccessMock).not.toHaveBeenCalled()
    expect(showErrorMock).toHaveBeenCalledWith('common.unknownError')
    expect(store.unreadCount).toBe(1)
  })

  it('renders announcement detail using shared announcement-content class', async () => {
    const store = useAnnouncementStore()
    store.announcements = [makeAnnouncement(1, { content: '<ul><li>item</li></ul><pre><code>code</code></pre>' })]
    markReadMock.mockResolvedValueOnce(undefined)

    const wrapper = mount(AnnouncementBell, {
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
          Transition: true,
        },
      },
    })

    const setupState = (wrapper.vm as any).$?.setupState
    setupState.openDetail(store.announcements[0])
    await flushPromises()

    const contentEl = wrapper.find('.announcement-content')
    expect(contentEl.exists()).toBe(true)
    expect(contentEl.html()).toContain('<li>item</li>')
    expect(contentEl.html()).toContain('<code>code</code>')
  })

  it('shows error state and retry button on 500 fetch failure, preserves unreadCount, and recovers on retry', async () => {
    const store = useAnnouncementStore()
    const existing = makeAnnouncement(1)
    store.announcements = [existing]
    listMock
      .mockRejectedValueOnce({ status: 500, message: 'Internal Server Error' })
      .mockResolvedValueOnce([existing, makeAnnouncement(2)])

    const wrapper = mount(AnnouncementBell, {
      global: {
        stubs: {
          Icon: true,
          Teleport: true,
          Transition: true,
        },
      },
    })

    const setupState = (wrapper.vm as any).$?.setupState
    setupState.openModal()
    await store.fetchAnnouncements(true)
    await flushPromises()

    expect(wrapper.find('[data-testid="announcements-error"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('announcements.loadFailed')
    expect(wrapper.text()).toContain('Internal Server Error')
    expect(store.announcements[0].read_at).toBeNull()
    expect(store.unreadCount).toBe(1)

    await wrapper.get('[data-testid="announcements-retry-btn"]').trigger('click')
    await flushPromises()

    expect(listMock).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[data-testid="announcements-error"]').exists()).toBe(false)
    expect(store.announcements).toHaveLength(2)
    expect(store.unreadCount).toBe(2)
    expect(markReadMock).not.toHaveBeenCalled()
  })
})
