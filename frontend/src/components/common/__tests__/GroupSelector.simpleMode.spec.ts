import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import type { SimpleModeGroupReference } from '@/types'
import GroupSelector from '../GroupSelector.vue'

const groups = [
  { id: 1, name: 'OpenAI basic', platform: 'openai' as const },
  { id: 2, name: 'Anthropic basic', platform: 'anthropic' as const },
  { id: 3, name: 'Composite hidden', platform: 'composite' as const },
]

function mountSelector(props: {
  modelValue: number[]
  groups: (SimpleModeGroupReference & { status?: string })[]
  groupsReady?: boolean
  platform?: string
  simpleMode?: boolean
  mixedScheduling?: boolean
}) {
  return mount(GroupSelector, {
    props: { ...props, simpleMode: props.simpleMode ?? true },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false })],
      stubs: { GroupBadge: { props: ['name', 'rateMultiplier', 'showRate'], template: '<span>{{ name }} {{ rateMultiplier === undefined ? "no-rate" : `${rateMultiplier}x` }}</span>' }, Icon: true },
    },
  })
}

describe('GroupSelector simple mode', () => {
  it('renders minimum references without NaN/undefined or advanced rate labels', async () => {
    const wrapper = mountSelector({ modelValue: [], groups })
    await flushPromises()
    expect(wrapper.text()).toContain('OpenAI basic no-rate')
    expect(wrapper.text()).not.toContain('undefined')
    expect(wrapper.text()).not.toContain('NaN')
    expect(wrapper.text()).not.toContain('3x')
  })

  it('excludes composite groups and emits cleanup for invalid/filtered selected IDs', async () => {
    const wrapper = mountSelector({ modelValue: [1, 3, 99], groups })
    await flushPromises()
    expect(wrapper.text()).not.toContain('Composite hidden')
    expect(wrapper.emitted('update:modelValue')).toEqual([[[1]]])
  })

  it('retains selections until the group list has loaded', async () => {
    const wrapper = mountSelector({ modelValue: [3, 99], groups, groupsReady: false })
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    await wrapper.setProps({ groupsReady: true })
    expect(wrapper.emitted('update:modelValue')).toEqual([[[]]])
  })

  it('keeps standard-mode composite and rate behavior unchanged', async () => {
    const wrapper = mount(GroupSelector, {
      props: { modelValue: [3], groups: [{ id: 3, name: 'Composite', platform: 'composite', rate_multiplier: 2 }] },
      global: {
        plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false })],
        stubs: {
          GroupBadge: { props: ['name', 'rateMultiplier'], template: '<span>{{ name }} {{ rateMultiplier }}x rate</span>' },
          Icon: true,
        },
      },
    })
    await flushPromises()
    expect(wrapper.text()).toContain('Composite')
    expect(wrapper.text()).toContain('2x rate')
  })

  it.each(['anthropic', 'openai', 'seedace', 'ollama'])(
    'allows composite for %s in standard mode and filters it in simple mode', async (platform) => {
      const platformGroups = [
        { id: 1, name: `${platform} group`, platform },
        { id: 2, name: 'Composite group', platform: 'composite' },
      ]
      const standard = mountSelector({ modelValue: [], groups: platformGroups, platform, simpleMode: false })
      await flushPromises()
      expect(standard.text()).toContain('Composite group')
      await standard.get('input[value="2"]').setValue(true)
      expect(standard.emitted('update:modelValue')).toEqual([[[2]]])

      const simple = mountSelector({ modelValue: [1, 2], groups: platformGroups, platform, simpleMode: true })
      await flushPromises()
      expect(simple.text()).not.toContain('Composite group')
      expect(simple.emitted('update:modelValue')).toEqual([[[1]]])
    },
  )

  it('includes composite alongside mixed-scheduling groups for Antigravity in standard mode', () => {
    const wrapper = mountSelector({
      modelValue: [], groups, platform: 'antigravity', simpleMode: false, mixedScheduling: true,
    })
    expect(wrapper.find('input[value="2"]').exists()).toBe(true)
    expect(wrapper.find('input[value="3"]').exists()).toBe(true)
    expect(wrapper.find('input[value="1"]').exists()).toBe(false)
  })

  it('keeps a bound inactive group available for removal in simple mode', async () => {
    const inactiveGroup = { id: 4, name: 'Inactive group', platform: 'openai' as const, status: 'inactive' }
    const wrapper = mountSelector({ modelValue: [4], groups: [inactiveGroup], platform: 'openai' })
    await flushPromises()

    expect(wrapper.text()).toContain('Inactive group')
    expect(wrapper.find('[data-testid="group-inactive-badge"]').exists()).toBe(true)
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    await wrapper.get('input[type="checkbox"]').setValue(false)
    expect(wrapper.emitted('update:modelValue')).toEqual([[[]]])
  })

  it.each([false, true])(
    'hides unbound inactive/disabled and incompatible groups when simpleMode=%s',
    async (simpleMode) => {
      const mixedGroups = [
        { id: 1, name: 'Active OpenAI', platform: 'openai' as const, status: 'active' },
        { id: 2, name: 'Unbound Inactive', platform: 'openai' as const, status: 'inactive' },
        { id: 3, name: 'Unbound Disabled', platform: 'openai' as const, status: 'disabled' },
        { id: 4, name: 'Bound Inactive', platform: 'openai' as const, status: 'inactive' },
        { id: 5, name: 'Incompatible Anthropic', platform: 'anthropic' as const, status: 'active' },
      ]
      const wrapper = mountSelector({
        modelValue: [4],
        groups: mixedGroups,
        platform: 'openai',
        simpleMode,
      })
      await flushPromises()

      expect(wrapper.find('input[value="1"]').exists()).toBe(true)
      expect(wrapper.find('input[value="4"]').exists()).toBe(true)
      expect(wrapper.find('input[value="2"]').exists()).toBe(false)
      expect(wrapper.find('input[value="3"]').exists()).toBe(false)
      expect(wrapper.find('input[value="5"]').exists()).toBe(false)

      // Bound inactive group can be unchecked and re-checked (undo) before save
      const boundCheckbox = wrapper.get('input[value="4"]')
      await boundCheckbox.setValue(false)
      expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([[]])

      await wrapper.setProps({ modelValue: [] })
      await flushPromises()
      // Originally bound inactive group remains visible so user can undo
      expect(wrapper.find('input[value="4"]').exists()).toBe(true)
      await wrapper.get('input[value="4"]').setValue(true)
      expect(wrapper.emitted('update:modelValue')?.[1]).toEqual([[4]])

      // Unbound inactive group is still hidden and cannot be checked via handler
      expect(wrapper.find('input[value="2"]').exists()).toBe(false)
      expect(wrapper.find('input[value="3"]').exists()).toBe(false)
      expect(wrapper.find('input[value="5"]').exists()).toBe(false)
    },
  )

  it('rejects newly adding an unbound inactive group even if boundGroupIds is explicitly empty', async () => {
    const wrapper = mount(GroupSelector, {
      props: {
        modelValue: [],
        boundGroupIds: [],
        groups: [
          { id: 1, name: 'Active OpenAI', platform: 'openai' as const, status: 'active' },
          { id: 2, name: 'Inactive OpenAI', platform: 'openai' as const, status: 'inactive' },
        ],
        platform: 'openai',
        simpleMode: false,
      },
      global: {
        plugins: [createI18n({ legacy: false, locale: 'en', missingWarn: false })],
        stubs: { GroupBadge: true, Icon: true },
      },
    })
    await flushPromises()
    expect(wrapper.find('input[value="1"]').exists()).toBe(true)
    expect(wrapper.find('input[value="2"]').exists()).toBe(false)
  })
})
