import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import DataTable from '../DataTable.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}))

beforeEach(() => {
  vi.stubGlobal('matchMedia', vi.fn().mockImplementation((query: string) => ({
    matches: query.includes('min-width: 768px'),
    media: query,
    onchange: null,
    addListener: vi.fn(),
    removeListener: vi.fn(),
    addEventListener: vi.fn(),
    removeEventListener: vi.fn(),
    dispatchEvent: vi.fn(),
  })))
})

describe('DataTable custom sortable header', () => {
  it('keeps sort indicators, aria-sort, click sorting, and slot props for custom header slots', async () => {
    const wrapper = mount(DataTable, {
      props: {
        columns: [
          { key: 'name', label: 'Name', sortable: true },
          { key: 'value', label: 'Value', sortable: false },
        ],
        data: [
          { id: 1, name: 'Beta', value: 2 },
          { id: 2, name: 'Alpha', value: 1 },
        ],
        defaultSortKey: 'name',
        defaultSortOrder: 'asc',
        serverSideSort: true,
      },
      slots: {
        'header-name': `<template #header-name="{ sortKey, sortOrder }">
          <span data-test="custom-name-header" :data-sort-key="sortKey" :data-sort-order="sortOrder">Custom Name</span>
        </template>`,
      },
    })

    await wrapper.vm.$nextTick()

    const nameHeader = wrapper.findAll('th')[0]
    const customLabel = nameHeader.get('[data-test="custom-name-header"]')
    expect(customLabel.text()).toBe('Custom Name')
    expect(customLabel.attributes('data-sort-key')).toBe('name')
    expect(customLabel.attributes('data-sort-order')).toBe('asc')
    expect(nameHeader.attributes('aria-sort')).toBe('ascending')
    expect(nameHeader.find('[aria-hidden="true"]').findAll('svg')).toHaveLength(2)
    expect(nameHeader.findAll('svg')[0].classes()).toContain('text-primary-600')
    expect(nameHeader.findAll('svg')[1].classes()).toContain('text-gray-300')

    await nameHeader.trigger('click')
    expect(wrapper.emitted('sort')).toEqual([['name', 'desc']])
    expect(nameHeader.attributes('aria-sort')).toBe('descending')
    expect(nameHeader.get('[data-test="custom-name-header"]').attributes('data-sort-order')).toBe('desc')
    expect(nameHeader.findAll('svg')[0].classes()).toContain('text-gray-300')
    expect(nameHeader.findAll('svg')[1].classes()).toContain('text-primary-600')

    const valueHeader = wrapper.findAll('th')[1]
    expect(valueHeader.attributes('aria-sort')).toBeUndefined()
    expect(valueHeader.findAll('svg')).toHaveLength(0)
  })

  it('handles null or undefined row entries without crashing', async () => {
    const wrapper = mount(DataTable, {
      props: {
        columns: [{ key: 'name', label: 'Name' }],
        data: [{ id: 1, name: 'Valid' }, null as any, undefined as any]
      }
    })
    await wrapper.vm.$nextTick()
    expect(wrapper.text()).toContain('Valid')
    expect(wrapper.findAll('tbody tr')).toHaveLength(3)
  })
})
