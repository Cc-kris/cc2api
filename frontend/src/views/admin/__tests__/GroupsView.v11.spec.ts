import { beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

import i18n, { loadLocaleMessages, setLocale } from '@/i18n'
import GroupsView from '../GroupsView.vue'

const { createGroup, updateGroup, getLiveCapability, showSuccess, showError } = vi.hoisted(() => ({
  createGroup: vi.fn(),
  updateGroup: vi.fn(),
  getLiveCapability: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    groups: {
      list: vi.fn().mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 0 }),
      getAll: vi.fn().mockResolvedValue([]),
      getUsageSummary: vi.fn().mockResolvedValue([]),
      getCapacitySummary: vi.fn().mockResolvedValue([]),
      getModelsListCandidates: vi.fn().mockResolvedValue([]),
      create: createGroup,
      update: updateGroup,
      getLiveCapability,
    },
    accounts: { list: vi.fn().mockResolvedValue({ items: [], total: 0 }), getById: vi.fn() },
  },
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showSuccess, showInfo: vi.fn(), showWarning: vi.fn() }),
}))
vi.mock('@/stores/onboarding', () => ({
  useOnboardingStore: () => ({ isCurrentStep: () => false, nextStep: vi.fn() }),
}))

const ConfirmDialogStub = {
  name: 'ConfirmDialog',
  props: ['show', 'title', 'message', 'confirmText', 'cancelText'],
  emits: ['confirm', 'cancel'],
  template: `
    <div v-if="show" data-testid="confirm-dialog">
      <span data-testid="confirm-dialog-message">{{ message }}</span>
      <button type="button" data-testid="confirm-dialog-confirm" @click="$emit('confirm')">{{ confirmText }}</button>
      <button type="button" data-testid="confirm-dialog-cancel" @click="$emit('cancel')">{{ cancelText }}</button>
    </div>
  `,
}

const mountView = async () => {
  const wrapper = mount(GroupsView, {
    global: {
      plugins: [i18n],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot /></div>' },
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' },
        DataTable: true,
        Pagination: true,
        ConfirmDialog: ConfirmDialogStub,
        EmptyState: true,
        Select: true,
        PlatformIcon: true,
        Icon: true,
        GroupRateMultipliersModal: true,
        GroupRPMOverridesModal: true,
        GroupCapacityBadge: true,
        GroupSearchPriceField: {
          template: '<div />',
          methods: { validate: () => null },
        },
        GroupVideoModelPrices: {
          template: '<div />',
          methods: { validate: () => ({}) },
        },
        GroupI18nField: true,
        GroupModelAllowlistField: true,
        GroupModelPricingEditor: true,
        ReasoningEffortPolicyFields: true,
        CodexManifestAccountsField: true,
        VueDraggable: true,
      },
    },
  })
  await flushPromises()
  return wrapper
}

describe('GroupsView V11 Grok Voice pricing & OpenAI Live capability', () => {
  beforeAll(async () => {
    setActivePinia(createPinia())
    await loadLocaleMessages('en')
    await setLocale('en')
  })

  beforeEach(() => {
    createGroup.mockReset().mockResolvedValue({ id: 10 })
    updateGroup.mockReset().mockResolvedValue({ id: 10 })
    getLiveCapability.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
  })

  it('distinguishes null vs 0 vs positive numbers for Grok Voice audio pricing on create', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.openCreateModal()
    vm.createForm.name = 'Grok Voice'
    vm.createForm.platform = 'grok'
    await flushPromises()

    await wrapper.get('[data-testid="create-audio-realtime-price"]').setValue('')
    await wrapper.get('[data-testid="create-audio-tts-price"]').setValue('0')
    await wrapper.get('[data-testid="create-audio-stt-price"]').setValue('0.125')

    await vm.handleCreateGroup()
    await flushPromises()

    expect(createGroup).toHaveBeenCalledTimes(1)
    expect(createGroup.mock.calls[0][0]).toMatchObject({
      audio_realtime_price_per_min: null,
      audio_tts_price_per_million_chars: 0,
      audio_stt_price_per_hour: 0.125,
    })
  })

  it('rejects negative and invalid Grok Voice audio prices without submitting', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.openCreateModal()
    vm.createForm.name = 'Bad Audio'
    vm.createForm.platform = 'grok'
    await flushPromises()

    await wrapper.get('[data-testid="create-audio-realtime-price"]').setValue('-0.05')
    await vm.handleCreateGroup()
    expect(createGroup).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalled()

    showError.mockReset()
    await wrapper.get('[data-testid="create-audio-realtime-price"]').setValue('abc')
    await vm.handleCreateGroup()
    expect(createGroup).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalled()
  })

  it('preserves null vs 0 vs positive Grok Voice audio prices during edit backfill and update', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    await vm.handleEdit({
      id: 21,
      name: 'Grok Edit',
      description: '',
      platform: 'grok',
      rate_multiplier: 1,
      is_exclusive: false,
      status: 'active',
      subscription_type: 'standard',
      allow_image_generation: false,
      image_count_billing: false,
      image_rate_independent: false,
      image_rate_multiplier: 1,
      image_price_1k: null,
      image_price_2k: null,
      image_price_4k: null,
      video_rate_independent: false,
      video_rate_multiplier: 1,
      video_price_480p: null,
      video_price_720p: null,
      video_price_1080p: null,
      audio_realtime_price_per_min: 0,
      audio_tts_price_per_million_chars: null,
      audio_stt_price_per_hour: 0.25,
      supported_model_scopes: [],
      model_routing: {},
    })
    await flushPromises()

    expect((wrapper.get('[data-testid="edit-audio-realtime-price"]').element as HTMLInputElement).value).toBe('0')
    expect((wrapper.get('[data-testid="edit-audio-tts-price"]').element as HTMLInputElement).value).toBe('')
    expect((wrapper.get('[data-testid="edit-audio-stt-price"]').element as HTMLInputElement).value).toBe('0.25')

    await vm.handleUpdateGroup()
    await flushPromises()

    expect(updateGroup).toHaveBeenCalledTimes(1)
    expect(updateGroup.mock.calls[0][1]).toMatchObject({
      audio_realtime_price_per_min: 0,
      audio_tts_price_per_million_chars: null,
      audio_stt_price_per_hour: 0.25,
    })
  })

  it('checks live capability and requires ConfirmDialog confirmation when unsupported or failing', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.openCreateModal()
    vm.createForm.name = 'OpenAI Live'
    vm.createForm.platform = 'openai'
    await flushPromises()

    const toggle = wrapper.get('[data-testid="create-allow-live-toggle"]')
    expect(toggle.attributes('aria-checked')).toBe('false')

    // Unsupported -> shows ConfirmDialog with reason; cancel leaves switch off.
    getLiveCapability.mockResolvedValueOnce({
      supported: false,
      reason: 'DeviceCheck unavailable',
    })
    await toggle.trigger('click')
    await flushPromises()

    expect(getLiveCapability).toHaveBeenCalledTimes(1)
    expect(vm.createForm.allow_live).toBe(false)
    expect(createGroup).not.toHaveBeenCalled()
    expect(wrapper.get('[data-testid="confirm-dialog-message"]').text()).toContain('DeviceCheck unavailable')

    await wrapper.get('[data-testid="confirm-dialog-cancel"]').trigger('click')
    await flushPromises()
    expect(vm.createForm.allow_live).toBe(false)
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false)

    // Network failure -> shows ConfirmDialog; confirm turns switch on only in current form.
    getLiveCapability.mockRejectedValueOnce(new Error('timeout'))
    await toggle.trigger('click')
    await flushPromises()
    expect(vm.createForm.allow_live).toBe(false)

    await wrapper.get('[data-testid="confirm-dialog-confirm"]').trigger('click')
    await flushPromises()
    expect(vm.createForm.allow_live).toBe(true)
    expect(vm.editForm.allow_live).toBe(false)
    expect(createGroup).not.toHaveBeenCalled()

    // Switching platform away from openai resets allow_live to false.
    vm.createForm.platform = 'anthropic'
    await flushPromises()
    expect(vm.createForm.allow_live).toBe(false)
    expect(wrapper.find('[data-testid="create-allow-live-toggle"]').exists()).toBe(false)
  })

  it('enables allow_live without dialog when server reports supported: true', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    vm.openCreateModal()
    vm.createForm.platform = 'openai'
    await flushPromises()

    getLiveCapability.mockResolvedValueOnce({ supported: true })
    await wrapper.get('[data-testid="create-allow-live-toggle"]').trigger('click')
    await flushPromises()

    expect(vm.createForm.allow_live).toBe(true)
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false)
    expect(createGroup).not.toHaveBeenCalled()
  })

  it.each([
    ['supported: true', 'resolve', { supported: true }],
    ['supported: false', 'resolve', { supported: false, reason: 'Group A stale reason' }],
    ['reject', 'reject', new Error('Group A timeout')],
  ] as const)(
    'ignores late live capability response (%s) from group A after switching to group B',
    async (_label, mode, outcome) => {
      let resolveA!: (v: unknown) => void
      let rejectA!: (e: unknown) => void
      const deferredA = new Promise((resolve, reject) => {
        resolveA = resolve
        rejectA = reject
      })
      getLiveCapability.mockReturnValueOnce(deferredA)

      const makeOpenAIGroup = (id: number, name: string) => ({
        id,
        name,
        description: '',
        platform: 'openai',
        rate_multiplier: 1,
        is_exclusive: false,
        status: 'active',
        subscription_type: 'standard',
        allow_image_generation: false,
        image_count_billing: false,
        image_rate_independent: false,
        image_rate_multiplier: 1,
        image_price_1k: null,
        image_price_2k: null,
        image_price_4k: null,
        video_rate_independent: false,
        video_rate_multiplier: 1,
        video_price_480p: null,
        video_price_720p: null,
        video_price_1080p: null,
        allow_live: false,
        supported_model_scopes: [],
        model_routing: {},
      })

      const wrapper = await mountView()
      const vm = wrapper.vm as any

      // Open group A and click toggle (request A stays pending).
      await vm.handleEdit(makeOpenAIGroup(101, 'Group A'))
      await flushPromises()
      await wrapper.get('[data-testid="edit-allow-live-toggle"]').trigger('click')
      expect(getLiveCapability).toHaveBeenCalledTimes(1)

      // Close A and open B before A settles.
      vm.closeEditModal()
      await flushPromises()
      await vm.handleEdit(makeOpenAIGroup(202, 'Group B'))
      await flushPromises()

      // Settle A's stale request — must NOT touch group B or show a dialog.
      if (mode === 'resolve') resolveA(outcome)
      else rejectA(outcome)
      await flushPromises()

      expect(vm.editingGroup.id).toBe(202)
      expect(vm.editForm.allow_live).toBe(false)
      expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false)

      // Group B can still run its own capability check immediately.
      getLiveCapability.mockResolvedValueOnce({ supported: true })
      await wrapper.get('[data-testid="edit-allow-live-toggle"]').trigger('click')
      await flushPromises()
      expect(getLiveCapability).toHaveBeenCalledTimes(2)
      expect(vm.editForm.allow_live).toBe(true)
    }
  )

  it('round-trips DECIMAL(20,8) small audio prices without scientific notation and rejects >8 decimals', async () => {
    const wrapper = await mountView()
    const vm = wrapper.vm as any
    await vm.handleEdit({
      id: 31,
      name: 'Grok Precision',
      description: '',
      platform: 'grok',
      rate_multiplier: 1,
      is_exclusive: false,
      status: 'active',
      subscription_type: 'standard',
      allow_image_generation: false,
      image_count_billing: false,
      image_rate_independent: false,
      image_rate_multiplier: 1,
      image_price_1k: null,
      image_price_2k: null,
      image_price_4k: null,
      video_rate_independent: false,
      video_rate_multiplier: 1,
      video_price_480p: null,
      video_price_720p: null,
      video_price_1080p: null,
      audio_realtime_price_per_min: 0.00000001,
      audio_tts_price_per_million_chars: 0.0000001,
      audio_stt_price_per_hour: 0.12345678,
      supported_model_scopes: [],
      model_routing: {},
    })
    await flushPromises()

    expect((wrapper.get('[data-testid="edit-audio-realtime-price"]').element as HTMLInputElement).value).toBe('0.00000001')
    expect((wrapper.get('[data-testid="edit-audio-tts-price"]').element as HTMLInputElement).value).toBe('0.0000001')
    expect((wrapper.get('[data-testid="edit-audio-stt-price"]').element as HTMLInputElement).value).toBe('0.12345678')

    // Valid round-trip save succeeds.
    await vm.handleUpdateGroup()
    await flushPromises()
    expect(updateGroup).toHaveBeenCalledTimes(1)
    expect(updateGroup.mock.calls[0][1]).toMatchObject({
      audio_realtime_price_per_min: 0.00000001,
      audio_tts_price_per_million_chars: 0.0000001,
      audio_stt_price_per_hour: 0.12345678,
    })

    // Re-open and reject 9-decimal value (would round to 0/free in DECIMAL(20,8)).
    updateGroup.mockReset()
    showError.mockReset()
    await vm.handleEdit({
      id: 31,
      name: 'Grok Precision',
      description: '',
      platform: 'grok',
      rate_multiplier: 1,
      is_exclusive: false,
      status: 'active',
      subscription_type: 'standard',
      allow_image_generation: false,
      image_count_billing: false,
      image_rate_independent: false,
      image_rate_multiplier: 1,
      image_price_1k: null,
      image_price_2k: null,
      image_price_4k: null,
      video_rate_independent: false,
      video_rate_multiplier: 1,
      video_price_480p: null,
      video_price_720p: null,
      video_price_1080p: null,
      audio_realtime_price_per_min: null,
      audio_tts_price_per_million_chars: null,
      audio_stt_price_per_hour: null,
      supported_model_scopes: [],
      model_routing: {},
    })
    await flushPromises()
    await wrapper.get('[data-testid="edit-audio-realtime-price"]').setValue('0.000000001')
    await vm.handleUpdateGroup()
    expect(updateGroup).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalled()

    showError.mockReset()
    await wrapper.get('[data-testid="edit-audio-realtime-price"]').setValue('1000000000000')
    await vm.handleUpdateGroup()
    expect(updateGroup).not.toHaveBeenCalled()
    expect(showError).toHaveBeenCalled()
  })
})
