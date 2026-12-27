import { describe, expect, it } from 'vitest'
import { resolveDocumentTitle, resolveRouteDocumentTitle } from '@/router/title'

describe('resolveDocumentTitle', () => {
  it('formats route title with site name', () => {
    expect(resolveDocumentTitle('Dashboard', 'Acme')).toBe('Dashboard - Acme')
    expect(resolveDocumentTitle('', 'Acme')).toBe('Acme')
  })
})

describe('resolveRouteDocumentTitle', () => {
  it('uses configured custom menu item label for CustomPage routes', () => {
    const route = {
      name: 'CustomPage',
      params: { id: 'scheduler' },
      meta: { title: 'Custom Page' }
    }

    expect(resolveRouteDocumentTitle(route, 'EzouAPI')).toBe('Custom Page - EzouAPI')
    expect(resolveRouteDocumentTitle(route, 'EzouAPI', [
      {
        id: 'scheduler',
        label: '账号调度器',
        icon_svg: '',
        url: 'https://example.com',
        visibility: 'admin',
        sort_order: 0
      }
    ])).toBe('账号调度器 - EzouAPI')
  })
})
