import { beforeEach, describe, it, expect, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import UserAllowedGroupsModal from '../UserAllowedGroupsModal.vue'

const updateUserMock = vi.fn()
const listGroupsMock = vi.fn()
const showSuccessMock = vi.fn()

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key }),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    users: {
      update: (...args: any[]) => updateUserMock(...args),
    },
    groups: {
      list: (...args: any[]) => listGroupsMock(...args),
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess: showSuccessMock,
    showError: vi.fn(),
  }),
}))

const groups = [
  { id: 1, name: 'Exclusive A', platform: 'anthropic', is_exclusive: true, rate_multiplier: 1, subscription_type: 'standard', status: 'active' },
  { id: 2, name: 'Public B', platform: 'openai', is_exclusive: false, rate_multiplier: 1, subscription_type: 'standard', status: 'active' },
  { id: 3, name: 'Public C', platform: 'gemini', is_exclusive: false, rate_multiplier: 1, subscription_type: 'standard', status: 'active' },
]

const makeUser = (overrides: Record<string, unknown> = {}) => ({
  id: 9,
  email: 'user@example.test',
  allowed_groups: [],
  group_rates: {},
  restrict_public_groups: false,
  ...overrides,
})

async function mountModal(user: Record<string, unknown>) {
  listGroupsMock.mockResolvedValue({ items: groups })
  const wrapper = mount(UserAllowedGroupsModal, {
    props: { show: false, user: user as any },
    global: { stubs: { BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' } } },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

describe('UserAllowedGroupsModal restrict public groups (V09-R13 / AC34)', () => {
  // Mocks are module-scoped; reset call history so each case starts clean.
  beforeEach(() => {
    updateUserMock.mockReset()
    listGroupsMock.mockReset()
  })

  it('shows public groups as always-available when the restriction is off', async () => {
    const wrapper = await mountModal(makeUser())
    const publicCheckboxes = wrapper.findAll('input[type="checkbox"]')
    // Only the exclusive group has an interactive checkbox while restriction is off.
    expect(publicCheckboxes).toHaveLength(1)
    expect((wrapper.find('[role="switch"]').attributes('aria-checked'))).toBe('false')
  })

  it('does not write public group ids when saving with restriction off', async () => {
    updateUserMock.mockResolvedValue({})
    const wrapper = await mountModal(makeUser())
    await wrapper.findAll('button').at(-1)!.trigger('click')
    await flushPromises()
    expect(updateUserMock).toHaveBeenCalledTimes(1)
    const payload = updateUserMock.mock.calls[0][1]
    expect(payload.allowed_groups).toEqual([])
    expect(payload.restrict_public_groups).toBeUndefined()
  })

  it('lets admins pick public groups once the restriction is on and sends only those ids', async () => {
    updateUserMock.mockResolvedValue({})
    const wrapper = await mountModal(makeUser())
    await wrapper.find('[role="switch"]').trigger('click')
    await flushPromises()

    const publicCheckboxes = wrapper.findAll('input[type="checkbox"]')
    expect(publicCheckboxes).toHaveLength(3)

    // Toggle public group 2 only.
    await publicCheckboxes[1].trigger('change')
    await wrapper.findAll('button').at(-1)!.trigger('click')
    await flushPromises()

    const payload = updateUserMock.mock.calls[0][1]
    expect(payload.allowed_groups).toEqual([2])
    expect(payload.restrict_public_groups).toBe(true)
  })

  it('rehydrates the switch and public selection from the stored user', async () => {
    const wrapper = await mountModal(makeUser({ allowed_groups: [3], restrict_public_groups: true }))
    expect(wrapper.find('[role="switch"]').attributes('aria-checked')).toBe('true')
    const boxes = wrapper.findAll('input[type="checkbox"]')
    const checked = boxes.filter((b) => (b.element as HTMLInputElement).checked)
    expect(checked).toHaveLength(1)
    expect((checked[0].element as HTMLInputElement).getAttribute('aria-label')).toBe('Public C')
  })

  it('emits false when the restriction is turned back off', async () => {
    updateUserMock.mockResolvedValue({})
    const wrapper = await mountModal(makeUser({ allowed_groups: [2], restrict_public_groups: true }))
    await wrapper.find('[role="switch"]').trigger('click')
    await flushPromises()
    await wrapper.findAll('button').at(-1)!.trigger('click')
    await flushPromises()

    const payload = updateUserMock.mock.calls[0][1]
    expect(payload.restrict_public_groups).toBe(false)
    // With restriction off, public ids are not carried as extra authorization.
    expect(payload.allowed_groups).toEqual([])
  })
})