import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import BulkEditKeysModal from '../BulkEditKeysModal.vue'
import type { ApiKey, Group } from '@/types'

const { bulkUpdate, showSuccess, showError } = vi.hoisted(() => ({
  bulkUpdate: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => params ? `${key}:${JSON.stringify(params)}` : key })
}))

vi.mock('@/api', () => ({
  keysAPI: { bulkUpdate }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showSuccess, showError })
}))

const BaseDialogStub = defineComponent({
  props: ['show'],
  emits: ['close'],
  template: '<div v-if="show"><slot /><slot name="footer" /></div>'
})

const SelectStub = defineComponent({
  props: ['modelValue', 'options', 'disabled'],
  emits: ['update:modelValue'],
  template: `<select :value="modelValue ?? ''" :disabled="disabled" @change="$emit('update:modelValue', options.find(o => String(o.value) === $event.target.value)?.value ?? null)">
    <option value="" />
    <option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option>
  </select>`
})

const keys = [
  { id: 1, name: 'Alpha', quota: 50, quota_used: 12.5, status: 'active', group_id: 10 },
  { id: 2, name: 'Beta', quota: 100, quota_used: 33.2, status: 'active', group_id: 10 }
] as ApiKey[]

const groups = [
  { id: 10, name: 'Group A' },
  { id: 20, name: 'Group B' }
] as Group[]

const mountModal = () =>
  mount(BulkEditKeysModal, {
    props: { show: true, selectedKeys: keys, groups },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        Select: SelectStub
      }
    }
  })

describe('BulkEditKeysModal (AC17)', () => {
  beforeEach(() => {
    bulkUpdate.mockReset()
    showSuccess.mockReset()
    showError.mockReset()
  })

  it('submits only checked fields and preserves unchecked fields and quota_used', async () => {
    bulkUpdate.mockResolvedValue({ succeededIds: [1, 2], failures: [] })
    const wrapper = mountModal()

    expect((wrapper.get('[data-test="bulk-edit-submit"]').element as HTMLButtonElement).disabled).toBe(true)

    await wrapper.get('[data-test="enable-quota"]').setValue(true)
    await wrapper.get('[data-test="quota-input"]').setValue('0')
    await wrapper.get('[data-test="enable-ip_whitelist"]').setValue(true)
    await wrapper.get('[data-test="ip_whitelist-input"]').setValue('10.0.0.1\n\n192.168.1.0/24')

    await wrapper.get('#bulk-edit-keys-form').trigger('submit')
    await flushPromises()

    expect(bulkUpdate).toHaveBeenCalledWith([1, 2], {
      quota: 0,
      ip_whitelist: ['10.0.0.1', '192.168.1.0/24']
    })
    expect(wrapper.emitted('updated')).toEqual([[[1, 2]]])
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(showSuccess).toHaveBeenCalledTimes(1)
  })

  it('keeps only failed keys for retry on partial failure', async () => {
    bulkUpdate
      .mockResolvedValueOnce({
        succeededIds: [1],
        failures: [{ id: 2, error: new Error('rate limit exceeded') }]
      })
      .mockResolvedValueOnce({
        succeededIds: [2],
        failures: []
      })

    const wrapper = mountModal()
    await wrapper.get('[data-test="enable-status"]').setValue(true)
    await wrapper.get('[data-test="status-input"]').setValue('inactive')
    await wrapper.get('#bulk-edit-keys-form').trigger('submit')
    await flushPromises()

    expect(wrapper.emitted('updated')).toEqual([[[1]]])
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(showError).toHaveBeenCalledTimes(1)
    expect(wrapper.get('[data-test="bulk-edit-failures"]').text()).toContain('Beta')
    expect(wrapper.get('[data-test="bulk-edit-failures"]').text()).toContain('rate limit exceeded')

    await wrapper.get('#bulk-edit-keys-form').trigger('submit')
    await flushPromises()

    expect(bulkUpdate).toHaveBeenNthCalledWith(2, [2], { status: 'inactive' })
    expect(wrapper.emitted('updated')).toEqual([[[1]], [[2]]])
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('sends empty string when neverExpires is checked', async () => {
    bulkUpdate.mockResolvedValue({ succeededIds: [1, 2], failures: [] })
    const wrapper = mountModal()

    await wrapper.get('[data-test="enable-expiration"]').setValue(true)
    await wrapper.get('[data-test="never-expires"]').setValue(true)
    await wrapper.get('#bulk-edit-keys-form').trigger('submit')
    await flushPromises()

    expect(bulkUpdate).toHaveBeenCalledWith([1, 2], { expires_at: '' })
  })
})
