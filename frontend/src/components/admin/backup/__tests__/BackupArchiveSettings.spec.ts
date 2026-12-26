import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import BackupArchiveSettings from '../BackupArchiveSettings.vue'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

describe('BackupArchiveSettings', () => {
  it('shows disabled hint when monthly archive is disabled', () => {
    const wrapper = mount(BackupArchiveSettings, {
      props: {
        modelValue: { enabled: false, days: [1], include_month_end: false, retain_count: 12 },
      },
    })
    expect(wrapper.text()).toContain('admin.backup.archive.disabledPreserveHint')
    expect(wrapper.find('[data-testid="archive-retain-count-input"]').exists()).toBe(false)
  })

  it('emits updated config on day toggle, month-end toggle, and zero retain_count', async () => {
    const wrapper = mount(BackupArchiveSettings, {
      props: {
        modelValue: { enabled: true, days: [1], include_month_end: false, retain_count: 12 },
      },
    })

    await wrapper.get('[data-testid="archive-day-15"]').trigger('click')
    expect(wrapper.emitted('update:modelValue')?.[0]?.[0]).toEqual({
      enabled: true,
      days: [1, 15],
      include_month_end: false,
      retain_count: 12,
    })

    await wrapper.get('[data-testid="archive-month-end-checkbox"]').setValue(true)
    expect(wrapper.emitted('update:modelValue')?.[1]?.[0]).toEqual({
      enabled: true,
      days: [1],
      include_month_end: true,
      retain_count: 12,
    })

    await wrapper.get('[data-testid="archive-retain-count-input"]').setValue('0')
    expect(wrapper.emitted('update:modelValue')?.[2]?.[0]).toEqual({
      enabled: true,
      days: [1],
      include_month_end: false,
      retain_count: 0,
    })
  })

  it('warns when enabled with no selected days and include_month_end disabled', () => {
    const wrapper = mount(BackupArchiveSettings, {
      props: {
        modelValue: { enabled: true, days: [], include_month_end: false, retain_count: 12 },
      },
    })
    expect(wrapper.find('[data-testid="archive-no-dates-warning"]').exists()).toBe(true)
  })
})
