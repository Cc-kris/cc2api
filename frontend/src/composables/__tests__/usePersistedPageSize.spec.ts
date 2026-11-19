import { afterEach, describe, expect, it } from 'vitest'

import { getPersistedPageSize } from '@/composables/usePersistedPageSize'

describe('usePersistedPageSize', () => {
  afterEach(() => {
    localStorage.clear()
    delete window.__APP_CONFIG__
  })

  it('uses the system table default instead of stale localStorage state', () => {
    window.__APP_CONFIG__ = {
      table_default_page_size: 1000,
      table_page_size_options: [20, 50, 1000]
    } as any
    localStorage.setItem('table-page-size', '50')
    localStorage.setItem('table-page-size-source', 'user')

    expect(getPersistedPageSize()).toBe(1000)
  })

  it('uses runtime configuration over an unmarked preference on page load', () => {
    localStorage.setItem('table-page-size', '50')
    window.__APP_CONFIG__ = {
      table_default_page_size: 100,
      table_page_size_options: [20, 50, 100]
    } as any

    expect(getPersistedPageSize()).toBe(100)
    window.__APP_CONFIG__.table_default_page_size = 20
    expect(getPersistedPageSize()).toBe(20)
    expect(localStorage.getItem('table-page-size')).toBe('50')
  })

  it('uses local storage when runtime configuration is absent, then the default', () => {
    localStorage.setItem('table-page-size', '50')
    expect(getPersistedPageSize()).toBe(50)
    localStorage.removeItem('table-page-size')
    expect(getPersistedPageSize()).toBe(20)
  })
})
