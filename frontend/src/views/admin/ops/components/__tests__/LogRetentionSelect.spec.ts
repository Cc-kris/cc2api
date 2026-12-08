import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import LogRetentionSelect from '../LogRetentionSelect.vue'

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) => (params ? `${key}:${JSON.stringify(params)}` : key)
  })
}))

// 组件名不能叫 Select：vue/no-reserved-component-names 会把 <Select> 视为 HTML 保留标签。
const SelectStub = defineComponent({
  name: 'SelectStub',
  props: {
    modelValue: { type: [String, Number], default: '' },
    options: { type: Array, default: () => [] }
  },
  emits: ['update:modelValue'],
  template: '<div class="select-stub" />'
})

describe('LogRetentionSelect', () => {
  it('emits preset numeric days and toggles custom input', async () => {
    const wrapper = mount(LogRetentionSelect, {
      props: { modelValue: 30, label: 'Retention' },
      global: { stubs: { Select: SelectStub } }
    })

    const select = wrapper.findComponent(SelectStub)
    expect(select.props('modelValue')).toBe(30)
    expect(wrapper.find('input[type="number"]').exists()).toBe(false)

    await select.vm.$emit('update:modelValue', 'custom')
    expect(wrapper.find('input[type="number"]').exists()).toBe(true)

    await wrapper.find('input[type="number"]').setValue('45')
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([45])
  })

  it('supports allowForever (0) when enabled', async () => {
    const wrapper = mount(LogRetentionSelect, {
      props: { modelValue: 0, label: 'Request Retention', allowForever: true },
      global: { stubs: { Select: SelectStub } }
    })

    const select = wrapper.findComponent(SelectStub)
    const options = select.props('options') as Array<{ value: number | string }>
    expect(options.some((o) => o.value === 0)).toBe(true)
    expect(select.props('modelValue')).toBe(0)
    expect(wrapper.find('input[type="number"]').exists()).toBe(false)
  })
})
