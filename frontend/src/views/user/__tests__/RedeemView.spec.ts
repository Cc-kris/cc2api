import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import RedeemView from '../RedeemView.vue'

const {
  redeemMock,
  getHistoryMock,
  getPublicSettingsMock,
  refreshUserMock,
  showSuccess,
  showWarning,
  showError
} = vi.hoisted(() => ({
  redeemMock: vi.fn(),
  getHistoryMock: vi.fn(),
  getPublicSettingsMock: vi.fn(),
  refreshUserMock: vi.fn(),
  showSuccess: vi.fn(),
  showWarning: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api', () => ({
  redeemAPI: {
    redeem: redeemMock,
    getHistory: getHistoryMock
  },
  authAPI: {
    getPublicSettings: getPublicSettingsMock
  }
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    user: { id: 1, balance: 10, concurrency: 2 },
    refreshUser: refreshUserMock
  })
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess,
    showWarning,
    showError
  })
}))

vi.mock('@/stores/subscriptions', () => ({
  useSubscriptionStore: () => ({
    fetchActiveSubscriptions: vi.fn().mockResolvedValue(undefined)
  })
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string) => key
  })
}))

const PaginationStub = {
  name: 'Pagination',
  props: ['page', 'total', 'pageSize'],
  emits: ['update:page', 'update:pageSize'],
  template: '<div data-test="pagination" :data-page="page" :data-total="total"><button data-test="next-page" @click="$emit(\'update:page\', page + 1)">next</button></div>'
}

function mountView() {
  return mount(RedeemView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        Icon: true,
        Pagination: PaginationStub
      }
    }
  })
}

describe('user RedeemView', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getPublicSettingsMock.mockResolvedValue({ contact_info: '' })
    getHistoryMock.mockResolvedValue({
      items: [
        { id: 1, code: 'ABCDEFGH1234', type: 'balance', value: 5, status: 'used', used_at: '2026-01-01T00:00:00Z', created_at: '2026-01-01T00:00:00Z' }
      ],
      total: 15,
      page: 1,
      page_size: 10,
      pages: 2
    })
  })

  it('requests paginated history and handles page changes', async () => {
    const wrapper = mountView()
    await flushPromises()

    expect(getHistoryMock).toHaveBeenCalledWith(1, 10)
    expect(wrapper.get('[data-test="pagination"]').attributes('data-total')).toBe('15')

    await wrapper.get('[data-test="next-page"]').trigger('click')
    await flushPromises()
    expect(getHistoryMock).toHaveBeenCalledWith(2, 10)
  })

  it('shows empty state when paginated history is empty', async () => {
    getHistoryMock.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 10, pages: 0 })
    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.text()).toContain('redeem.historyWillAppear')
    expect(wrapper.find('[data-test="pagination"]').exists()).toBe(false)
  })

  it('preserves redeem success state and warns when refreshUser fails', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => {})
    redeemMock.mockResolvedValue({
      message: 'ok',
      type: 'balance',
      value: 10,
      new_balance: 20
    })
    refreshUserMock.mockRejectedValueOnce(new Error('network blip'))

    const wrapper = mountView()
    await flushPromises()

    await wrapper.find('#code').setValue('VALID-CODE-1')
    await wrapper.find('form').trigger('submit.prevent')
    await flushPromises()

    expect(showSuccess).toHaveBeenCalledWith('redeem.codeRedeemSuccess')
    expect(showWarning).toHaveBeenCalledWith('redeem.userRefreshFailed')
    expect(showError).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('redeem.redeemSuccess')
    expect((wrapper.find('#code').element as HTMLInputElement).value).toBe('')
  })
})
