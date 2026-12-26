import { createPinia, setActivePinia } from 'pinia'
import { afterEach, expect, it, vi } from 'vitest'
import { getSettings, updateSettings, type DefaultSubscriptionSetting } from '@/api/admin/settings'
import { useAuthStore } from '@/stores/auth'

const { get, put, getCurrentUser } = vi.hoisted(() => ({
  get: vi.fn(), put: vi.fn(), getCurrentUser: vi.fn(),
}))
vi.mock('@/api/client', () => ({ apiClient: { get, put } }))
vi.mock('@/api', () => ({ authAPI: { getCurrentUser } }))

afterEach(() => localStorage.clear())

it('uses the existing default_subscriptions API across standard → simple → standard (AC86)', async () => {
  setActivePinia(createPinia())
  const auth = useAuthStore()
  auth.token = 'fixture-token'
  let persisted: DefaultSubscriptionSetting[] = [{ group_id: 7, validity_days: 30 }]
  get.mockImplementation(async () => ({ data: { default_subscriptions: persisted } }))
  put.mockImplementation(async (_path, payload: { default_subscriptions: DefaultSubscriptionSetting[] }) => {
    persisted = payload.default_subscriptions
    return { data: { default_subscriptions: persisted } }
  })
  const setServerMode = async (mode: 'simple' | 'standard') => {
    getCurrentUser.mockResolvedValueOnce({ data: { id: 1, run_mode: mode } })
    await auth.refreshUser()
    expect(auth.runMode).toBe(mode)
  }

  await setServerMode('standard')
  expect((await getSettings()).default_subscriptions).toEqual([{ group_id: 7, validity_days: 30 }])

  await setServerMode('simple')
  expect((await getSettings()).default_subscriptions).toEqual([{ group_id: 7, validity_days: 30 }])
  const defaults = [{ group_id: 7, validity_days: 45 }, { group_id: 8, validity_days: 15 }]
  expect((await updateSettings({ default_subscriptions: defaults })).default_subscriptions).toEqual(defaults)
  expect(put).toHaveBeenCalledWith('/admin/settings', { default_subscriptions: defaults })

  await setServerMode('standard')
  expect((await getSettings()).default_subscriptions).toEqual(defaults)
  expect(get.mock.calls).toEqual([['/admin/settings'], ['/admin/settings'], ['/admin/settings']])
  expect(put).toHaveBeenCalledTimes(1)
})
