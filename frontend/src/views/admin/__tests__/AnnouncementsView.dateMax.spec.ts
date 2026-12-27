import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AnnouncementsView from '../AnnouncementsView.vue'

const { list } = vi.hoisted(() => ({ list: vi.fn() }))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    announcements: { list, create: vi.fn(), update: vi.fn(), delete: vi.fn() },
    groups: { getAll: vi.fn().mockResolvedValue([]) },
    users: { listTags: vi.fn().mockResolvedValue([]) },
  },
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/composables/usePersistedPageSize', () => ({ getPersistedPageSize: () => 20 }))
vi.mock('vue-i18n', async () => ({ ...(await vi.importActual('vue-i18n')), useI18n: () => ({ t: (key: string) => key }) }))

describe('announcement datetime maximum', () => {
  beforeEach(() => list.mockReset().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 1 }))

  it('sets the supported maximum on both schedule controls', async () => {
    const wrapper = mount(AnnouncementsView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, TablePageLayout: { template: '<div><slot name="filters"/><slot name="table"/><slot name="pagination"/></div>' }, DataTable: true, EmptyState: { props: ['actionText'], emits: ['action'], template: '<button data-test="empty-action" @click="$emit(\'action\')">{{ actionText }}</button>' }, BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' }, Pagination: true, ConfirmDialog: true, Select: true, Icon: true, AnnouncementTargetingEditor: true, AnnouncementReadStatusDialog: true, AnnouncementRichTextEditor: true, AnnouncementPopup: true } } })
    await flushPromises()
    await wrapper.findAll('button').find((button) => button.text().includes('createAnnouncement'))!.trigger('click')
    const controls = wrapper.findAll('input[type="datetime-local"]')
    expect(controls).toHaveLength(2)
    expect(controls.map((input) => input.attributes('max'))).toEqual(['9999-12-31T23:59', '9999-12-31T23:59'])
  })
})
