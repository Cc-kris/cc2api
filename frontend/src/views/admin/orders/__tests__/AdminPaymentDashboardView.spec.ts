import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import AdminPaymentDashboardView from '../AdminPaymentDashboardView.vue'
import type { DashboardStats } from '@/types/payment'

const getDashboardMock = vi.fn()
const showErrorMock = vi.fn()

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key,
      locale: { value: 'en-US' },
    }),
  }
})

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: showErrorMock,
    showSuccess: vi.fn(),
  }),
}))

vi.mock('@/api/admin/payment', () => {
  const api = {
    getDashboard: (...args: unknown[]) => getDashboardMock(...args),
  }
  return {
    adminPaymentAPI: api,
    default: api,
  }
})

vi.mock('vue-chartjs', () => ({
  Line: {
    name: 'LineChart',
    props: ['data', 'options'],
    template: '<div data-testid="mock-line-chart">{{ JSON.stringify(data) }}</div>',
  },
}))

enableAutoUnmount(afterEach)

function mountView() {
  return mount(AdminPaymentDashboardView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        LoadingSpinner: { template: '<div data-testid="spinner" />' },
        Icon: { template: '<i />' },
      },
    },
  })
}

describe('AdminPaymentDashboardView multi-currency', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('handles empty currency maps without NaN or crash', async () => {
    const stats: DashboardStats = {
      today_amount: {},
      total_amount: {},
      today_count: 0,
      total_count: 0,
      avg_amount: {},
      pending_orders: 2,
      daily_series: [],
      payment_methods: [],
      top_users: {},
    }
    getDashboardMock.mockResolvedValue({ data: stats })

    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="dashboard-currency-tabs"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="stats-today-revenue"]').text()).toContain('—')
    expect(wrapper.get('[data-testid="stats-total-revenue"]').text()).toContain('—')
    expect(wrapper.get('[data-testid="stats-avg-amount"]').text()).toContain('—')
    expect(wrapper.text()).not.toContain('NaN')
    expect(wrapper.text()).toContain('payment.admin.noData')
  })

  it('renders single currency stats and charts accurately', async () => {
    const stats: DashboardStats = {
      today_amount: { CNY: 150.5 },
      total_amount: { CNY: 1200 },
      today_count: 3,
      total_count: 10,
      avg_amount: { CNY: 120 },
      pending_orders: 1,
      daily_series: [{ date: '2026-12-01', amount: { CNY: 150.5 }, count: 3 }],
      payment_methods: [{ type: 'alipay', amount: { CNY: 1200 }, count: 10 }],
      top_users: { CNY: [{ user_id: 1, email: 'cny@example.com', amount: 800 }] },
    }
    getDashboardMock.mockResolvedValue({ data: stats })

    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="currency-tab-CNY"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="stats-today-revenue"]').text()).toContain('150.50')
    expect(wrapper.get('[data-testid="stats-total-revenue"]').text()).toContain('1,200.00')
    expect(wrapper.get('[data-testid="top-users-leaderboard"]').text()).toContain('cny@example.com')
    expect(wrapper.get('[data-testid="payment-method-chart"]').text()).toContain('1,200.00')
    expect(wrapper.text()).not.toContain('NaN')
  })

  it('renders USD and CNY separately and switches chart/leaderboard by currency tab', async () => {
    const stats: DashboardStats = {
      today_amount: { CNY: 200, USD: 50 },
      total_amount: { CNY: 1000, USD: 300 },
      today_count: 4,
      total_count: 12,
      avg_amount: { CNY: 100, USD: 75 },
      pending_orders: 0,
      daily_series: [{ date: '2026-12-01', amount: { CNY: 200, USD: 50 }, count: 4 }],
      payment_methods: [
        { type: 'alipay', amount: { CNY: 1000 }, count: 8 },
        { type: 'stripe', amount: { USD: 300 }, count: 4 },
      ],
      top_users: {
        CNY: [{ user_id: 1, email: 'alice-cny@example.com', amount: 700 }],
        USD: [{ user_id: 2, email: 'bob-usd@example.com', amount: 250 }],
      },
    }
    getDashboardMock.mockResolvedValue({ data: stats })

    const wrapper = mountView()
    await flushPromises()

    // Totals show both currencies separately (never summed to 1300)
    const totalText = wrapper.get('[data-testid="stats-total-revenue"]').text()
    expect(totalText).toContain('CNY')
    expect(totalText).toContain('USD')
    expect(totalText).toContain('1,000.00')
    expect(totalText).toContain('300.00')
    expect(totalText).not.toContain('1,300')

    // Alphabetically CNY comes before USD
    expect(wrapper.get('[data-testid="top-users-leaderboard"]').text()).toContain('alice-cny@example.com')
    expect(wrapper.get('[data-testid="top-users-leaderboard"]').text()).not.toContain('bob-usd@example.com')
    expect(wrapper.get('[data-testid="mock-line-chart"]').text()).toContain('200')

    // Switch to USD
    await wrapper.get('[data-testid="currency-tab-USD"]').trigger('click')
    await nextTick()

    expect(wrapper.get('[data-testid="top-users-leaderboard"]').text()).toContain('bob-usd@example.com')
    expect(wrapper.get('[data-testid="top-users-leaderboard"]').text()).not.toContain('alice-cny@example.com')
    expect(wrapper.get('[data-testid="mock-line-chart"]').text()).toContain('50')
    expect(wrapper.get('[data-testid="payment-method-chart"]').text()).toContain('stripe')
  })

  it('ignores malformed array top_users and non-currency keys cleanly', async () => {
    const stats = {
      today_amount: [],
      total_amount: { 'bad-key': 100 },
      today_count: 0,
      total_count: 0,
      avg_amount: {},
      pending_orders: 0,
      daily_series: [],
      payment_methods: [],
      top_users: [{ user_id: 1, email: 'legacy@example.com', amount: 100 }],
    } as unknown as DashboardStats
    getDashboardMock.mockResolvedValue({ data: stats })

    const wrapper = mountView()
    await flushPromises()

    expect(wrapper.find('[data-testid="dashboard-currency-tabs"]').exists()).toBe(false)
    expect(wrapper.get('[data-testid="stats-total-revenue"]').text()).toContain('—')
    expect(wrapper.get('[data-testid="top-users-leaderboard"]').text()).toContain('payment.admin.noData')
    expect(wrapper.text()).not.toContain('NaN')
  })
})
