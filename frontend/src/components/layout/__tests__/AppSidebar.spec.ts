import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

import { describe, expect, it, vi } from 'vitest'
import { createPinia, setActivePinia } from 'pinia'
import { mount } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { useAppStore, useAuthStore } from '@/stores'
import AppSidebar from '../AppSidebar.vue'

const mockGetCurrentUser = vi.hoisted(() => vi.fn())
vi.mock('@/api/auth', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/auth')>()
  return {
    ...actual,
    authAPI: {
      ...actual.authAPI,
      getCurrentUser: (...args: unknown[]) => mockGetCurrentUser(...args)
    }
  }
})
vi.mock('vue-router', () => ({
  useRoute: () => ({ path: '/dashboard' }),
  useRouter: () => ({ push: vi.fn() })
}))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key })
}))

const componentPath = resolve(dirname(fileURLToPath(import.meta.url)), '../AppSidebar.vue')
const componentSource = readFileSync(componentPath, 'utf8')
const stylePath = resolve(dirname(fileURLToPath(import.meta.url)), '../../../style.css')
const styleSource = readFileSync(stylePath, 'utf8')

describe('AppSidebar custom SVG styles', () => {
  it('does not override uploaded SVG fill or stroke colors', () => {
    expect(componentSource).toContain('.sidebar-svg-icon {')
    expect(componentSource).toContain('color: currentColor;')
    expect(componentSource).toContain('display: block;')
    expect(componentSource).not.toContain('stroke: currentColor;')
    expect(componentSource).not.toContain('fill: none;')
  })
})

describe('AppSidebar header styles', () => {
  it('does not clip the version badge dropdown', () => {
    const sidebarHeaderBlockMatch = styleSource.match(/\.sidebar-header\s*\{[\s\S]*?\n {2}\}/)
    const sidebarBrandBlockMatch = componentSource.match(/\.sidebar-brand\s*\{[\s\S]*?\n\}/)

    expect(sidebarHeaderBlockMatch).not.toBeNull()
    expect(sidebarBrandBlockMatch).not.toBeNull()
    expect(sidebarHeaderBlockMatch?.[0]).not.toContain('@apply overflow-hidden;')
    expect(sidebarBrandBlockMatch?.[0]).not.toContain('overflow: hidden;')
  })
})


describe('AppSidebar cache management navigation', () => {
  it('keeps system settings as a single top-level entry for platform owners', () => {
    expect(componentSource).toContain("path: '/admin/settings'")
    expect(componentSource).toContain("label: t('nav.settings')")
    expect(componentSource).not.toContain("label: t('nav.generalSettings')")
  })
})

describe('AppSidebar finance navigation', () => {
  it('keeps business finance as the only upstream finance entry', () => {
    expect(componentSource).toContain("path: '/admin/finance'")
    expect(componentSource).toContain("label: t('nav.financeStats')")
    expect(componentSource).not.toContain("path: '/admin/upstreams'")
    expect(componentSource).not.toContain("nav.upstreamMaintenance")
  })
})

describe('AppSidebar custom menu navigation', () => {
  it('routes custom menu links through the custom page shell', () => {
    expect(componentSource).toContain('function resolveCustomMenuPath')
    expect(componentSource).toContain('return `/custom/${item.id}`')
    expect(componentSource.match(/path: resolveCustomMenuPath/g)?.length).toBe(3)
    expect(componentSource).not.toContain('nativeLink')
    expect(componentSource).not.toContain('isNativeCustomMenuLink')
    expect(componentSource).not.toContain('isNativeCustomMenuURL')
  })
})


describe('AppSidebar video generation navigation', () => {
  it('hides video generation from the shared user navigation', () => {
    expect(componentSource).not.toContain("path: '/video-generation'")
    expect(componentSource).not.toContain("label: t('nav.videoGeneration')")
  })
})

describe('AppSidebar model square navigation', () => {
  it('replaces the legacy available channels entry with Model Square', () => {
    expect(componentSource).toContain("path: '/model-square'")
    expect(componentSource).toContain("label: t('nav.modelSquare')")
    expect(componentSource).toContain('featureFlag: flagModelSquare')
    expect(componentSource).toContain('FeatureFlags.modelSquare')
    expect(componentSource).not.toContain("path: '/available-channels'")
  })
})

describe('AppSidebar simple-mode navigation', () => {
  it('keeps group management visible in simple mode', () => {
    expect(componentSource).toContain("path: '/admin/groups', label: t('nav.groups'), icon: FolderIcon }")
    expect(componentSource).not.toContain("path: '/admin/groups', label: t('nav.groups'), icon: FolderIcon, hideInSimpleMode: true")
  })
})

describe('AppSidebar security audit navigation', () => {
  it('keeps the security audit group visible in simple mode', () => {
    const match = componentSource.match(/\{[^{}]*path: '\/admin\/security-audit'[\s\S]*?children: \[[\s\S]*?\][\s\S]*?\}/)
    expect(match).not.toBeNull()
    expect(match?.[0]).toContain('featureFlag: flagRiskControl')
    expect(match?.[0]).not.toContain('hideInSimpleMode')
  })
})

describe('AppSidebar V10 navigation polish (R35)', () => {
  it('links the logo and brand title to /home while keeping VersionBadge outside the link', () => {
    expect(componentSource).toContain('data-testid="sidebar-logo-link"')
    expect(componentSource).toContain('to="/home"')
    const logoLinkMatch = componentSource.match(/<router-link[\s\S]*?data-testid="sidebar-logo-link"[\s\S]*?<\/router-link>/)
    expect(logoLinkMatch).not.toBeNull()
    expect(logoLinkMatch?.[0]).not.toContain('VersionBadge')
  })

  it('preserves sidebar scroll position across route transitions', () => {
    expect(componentSource).toContain('let savedSidebarScrollTop = 0')
    expect(componentSource).toContain('ref="sidebarNavRef"')
    expect(componentSource).toContain('@scroll="handleSidebarScroll"')
    expect(componentSource).toContain('restoreSidebarScroll')
  })

  it('auto-expands parent groups for active child routes and sub-routes', () => {
    expect(componentSource).toContain('function expandActiveGroups')
    expect(componentSource).toContain("route.path.startsWith(child.path + '/')")
    expect(componentSource).toContain('expandActiveGroups()')
  })
})

describe('AppSidebar MCP navigation', () => {
  it('shows the MCP entry with the official logo only when mcp_enabled is on', () => {
    expect(componentSource).toContain('const flagMCP = makeSidebarFlag(FeatureFlags.mcp)')
    expect(componentSource).toContain("h(Icon, { name: 'mcp' })")
    expect(componentSource).toContain("{ path: '/settings/mcp', label: t('mcp.title'), icon: MCPIcon, featureFlag: flagMCP }")
    expect(componentSource).toContain("if (flagMCP()) {\n      filtered.push({ path: '/settings/mcp', label: t('mcp.title'), icon: MCPIcon })")
  })

  async function mountSidebar(options: { mcpEnabled: boolean; role: 'user' | 'admin'; runMode: 'standard' | 'simple' }) {
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      writable: true,
      value: vi.fn().mockImplementation((query: string) => ({
        matches: false,
        media: query,
        onchange: null,
        addListener: vi.fn(),
        removeListener: vi.fn(),
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        dispatchEvent: vi.fn()
      }))
    })
    const pinia = createPinia()
    setActivePinia(pinia)
    const appStore = useAppStore()
    appStore.cachedPublicSettings = { mcp_enabled: options.mcpEnabled } as any
    appStore.publicSettingsLoaded = true
    const authStore = useAuthStore()
    mockGetCurrentUser.mockResolvedValueOnce({
      data: { id: 1, email: 'test@example.com', role: options.role, run_mode: options.runMode }
    })
    authStore.token = 'tok'
    await authStore.refreshUser()
    expect(authStore.isSimpleMode).toBe(options.runMode === 'simple')

    const RouterLinkStub = defineComponent({
      props: ['to'],
      setup(props, { slots }) {
        return () => h('a', { href: typeof props.to === 'string' ? props.to : '' }, slots.default?.())
      }
    })

    return mount(AppSidebar, {
      global: {
        plugins: [pinia],
        stubs: {
          'router-link': RouterLinkStub,
          RouterLink: RouterLinkStub,
          VersionBadge: true,
          transition: false
        }
      }
    })
  }

  it.each([
    ['user standard disabled', { mcpEnabled: false, role: 'user' as const, runMode: 'standard' as const }, false],
    ['user standard enabled', { mcpEnabled: true, role: 'user' as const, runMode: 'standard' as const }, true],
    ['user simple disabled', { mcpEnabled: false, role: 'user' as const, runMode: 'simple' as const }, false],
    ['user simple enabled', { mcpEnabled: true, role: 'user' as const, runMode: 'simple' as const }, true],
    ['admin standard disabled', { mcpEnabled: false, role: 'admin' as const, runMode: 'standard' as const }, false],
    ['admin standard enabled', { mcpEnabled: true, role: 'admin' as const, runMode: 'standard' as const }, true],
    ['admin simple disabled', { mcpEnabled: false, role: 'admin' as const, runMode: 'simple' as const }, false],
    ['admin simple enabled', { mcpEnabled: true, role: 'admin' as const, runMode: 'simple' as const }, true],
  ])('mounted sidebar gating: %s', async (_label, opts, visible) => {
    const wrapper = await mountSidebar(opts)
    expect(wrapper.find('a[href="/settings/mcp"]').exists()).toBe(visible)
    wrapper.unmount()
  })
})
