import { describe, expect, it, vi, beforeEach } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { useAnnouncementStore } from '../announcements'
import type { UserAnnouncement } from '@/types'

const { listMock, markReadMock } = vi.hoisted(() => ({
  listMock: vi.fn(),
  markReadMock: vi.fn(),
}))

vi.mock('@/api', () => ({
  announcementsAPI: {
    list: listMock,
    markRead: markReadMock,
  },
}))

function makeAnnouncement(id: number, overrides: Partial<UserAnnouncement> = {}): UserAnnouncement {
  return {
    id,
    title: `Ann ${id}`,
    content: 'Body',
    notify_mode: 'silent',
    read_at: null,
    created_at: '2026-01-01T00:00:00Z',
    ...overrides,
  } as UserAnnouncement
}

describe('useAnnouncementStore', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    listMock.mockReset()
    markReadMock.mockReset()
  })

  it('ignores superseded fetch responses so stale lists never overwrite newer ones', async () => {
    let resolveFirst!: (rows: UserAnnouncement[]) => void
    let resolveSecond!: (rows: UserAnnouncement[]) => void
    listMock
      .mockReturnValueOnce(new Promise((resolve) => { resolveFirst = resolve }))
      .mockReturnValueOnce(new Promise((resolve) => { resolveSecond = resolve }))

    const store = useAnnouncementStore()
    const first = store.fetchAnnouncements(true)
    const second = store.fetchAnnouncements(true)

    resolveSecond([makeAnnouncement(2)])
    await second
    expect(store.announcements.map((a) => a.id)).toEqual([2])

    resolveFirst([makeAnnouncement(1)])
    await first
    expect(store.announcements.map((a) => a.id)).toEqual([2])
  })

  it('ignores in-flight fetch responses after reset()', async () => {
    let resolveFetch!: (rows: UserAnnouncement[]) => void
    listMock.mockReturnValueOnce(new Promise((resolve) => { resolveFetch = resolve }))

    const store = useAnnouncementStore()
    const pending = store.fetchAnnouncements(true)
    store.reset()

    resolveFetch([makeAnnouncement(99)])
    await pending
    expect(store.announcements).toEqual([])
    expect(store.loading).toBe(false)
  })

  it('returns false and preserves unreadCount when markAsRead fails', async () => {
    const store = useAnnouncementStore()
    store.announcements = [makeAnnouncement(1), makeAnnouncement(2)]
    markReadMock.mockRejectedValueOnce(new Error('boom'))

    const ok = await store.markAsRead(1)
    expect(ok).toBe(false)
    expect(store.announcements[0].read_at).toBeNull()
    expect(store.unreadCount).toBe(2)
  })

  it('uses Promise.allSettled in markAllAsRead, updates fulfilled items, and rethrows first error', async () => {
    const store = useAnnouncementStore()
    store.announcements = [makeAnnouncement(1), makeAnnouncement(2), makeAnnouncement(3)]
    const boom = new Error('second failed')
    markReadMock
      .mockResolvedValueOnce(undefined)
      .mockRejectedValueOnce(boom)
      .mockResolvedValueOnce(undefined)

    await expect(store.markAllAsRead()).rejects.toBe(boom)
    expect(store.announcements[0].read_at).toBeTruthy()
    expect(store.announcements[1].read_at).toBeNull()
    expect(store.announcements[2].read_at).toBeTruthy()
    expect(store.unreadCount).toBe(1)
  })

  it('sets error on fetch failure without clearing items or unreadCount, and clears on retry success', async () => {
    const store = useAnnouncementStore()
    store.announcements = [makeAnnouncement(1)]
    listMock
      .mockRejectedValueOnce({ status: 500, message: 'Server down' })
      .mockResolvedValueOnce([makeAnnouncement(1), makeAnnouncement(2)])

    await store.fetchAnnouncements(true)
    expect(store.error).toBe('Server down')
    expect(store.announcements).toHaveLength(1)
    expect(store.unreadCount).toBe(1)

    await store.fetchAnnouncements(true)
    expect(store.error).toBeNull()
    expect(store.announcements).toHaveLength(2)
    expect(store.unreadCount).toBe(2)
  })

  it('dismissPopup awaits markAsRead and returns false on failure without marking read', async () => {
    const store = useAnnouncementStore()
    const ann = makeAnnouncement(10, { notify_mode: 'popup' })
    store.announcements = [ann]
    store.currentPopup = ann
    markReadMock.mockRejectedValueOnce(new Error('offline'))

    const ok = await store.dismissPopup()
    expect(ok).toBe(false)
    expect(store.currentPopup).toBeNull()
    expect(store.announcements[0].read_at).toBeNull()
    expect(store.unreadCount).toBe(1)
  })

  it('does not skip popups when a concurrent fetch completes during slow dismissPopup', async () => {
    vi.useFakeTimers()
    try {
      let resolveMarkRead!: () => void
      markReadMock.mockReturnValueOnce(new Promise<void>((resolve) => { resolveMarkRead = resolve }))

      const p1 = makeAnnouncement(1, { notify_mode: 'popup' })
      const p2 = makeAnnouncement(2, { notify_mode: 'popup' })
      const p3 = makeAnnouncement(3, { notify_mode: 'popup' })

      const store = useAnnouncementStore()
      // Initial fetch opens p1 (adding it to shownPopupIds) and queues p2
      listMock.mockResolvedValueOnce([p1, p2])
      await store.fetchAnnouncements(true)
      expect(store.currentPopup?.id).toBe(1)

      const dismissPromise = store.dismissPopup()
      expect(store.currentPopup).toBeNull()

      // Concurrent refresh arrives while markAsRead(1) is still in flight
      listMock.mockResolvedValueOnce([p1, p2, p3])
      await store.fetchAnnouncements(true)
      // Must NOT prematurely open p2/p3 while dismissing
      expect(store.currentPopup).toBeNull()

      resolveMarkRead()
      await dismissPromise

      await vi.advanceTimersByTimeAsync(300)
      expect(store.currentPopup?.id).toBe(2)

      // Even if a popup is already open when a reset happens, pending timer must be cleared
      markReadMock.mockResolvedValueOnce(undefined)
      const secondDismiss = store.dismissPopup()
      await secondDismiss
      store.reset()
      await vi.advanceTimersByTimeAsync(300)
      expect(store.currentPopup).toBeNull()
    } finally {
      vi.useRealTimers()
    }
  })
})
