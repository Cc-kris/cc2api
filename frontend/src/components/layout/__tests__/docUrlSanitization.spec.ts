import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { reactive } from 'vue'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

enableAutoUnmount(afterEach)

import { sanitizeUrl } from '@/utils/url'
import AppHeader from '../AppHeader.vue'
import HomeView from '@/views/HomeView.vue'
import KeyUsageView from '@/views/KeyUsageView.vue'

const { appStore, authStore, onboardingStore, adminSettingsStore } = vi.hoisted(() => ({
  appStore: {
    siteName: 'Sub2API',
    siteLogo: '',
    contactInfo: '',
    docUrl: '',
    billingMode: 'standard',
    subscriptionEnabled: false,
    publicSettingsLoaded: true,
    cachedPublicSettings: {
      site_name: 'Sub2API',
      site_logo: '',
      site_subtitle: 'AI Gateway',
      doc_url: '',
      home_content: '',
      compact_home_enabled: false,
      model_square_enabled: false,
      custom_menu_items: [] as Array<{ id: string; label: string }>,
    } as Record<string, any> | null,
    toggleMobileSidebar: vi.fn(),
    fetchPublicSettings: vi.fn(),
    showInfo: vi.fn(),
    showSuccess: vi.fn(),
    showError: vi.fn(),
  },
  authStore: {
    isAuthenticated: false,
    isAdmin: false,
    isSimpleMode: false,
    user: null as { email: string; username?: string; role?: string; balance?: number; avatar_url?: string } | null,
    checkAuth: vi.fn(),
    logout: vi.fn(),
  },
  onboardingStore: {
    replay: vi.fn(),
  },
  adminSettingsStore: {
    customMenuItems: [] as Array<{ id: string; label: string }>,
  },
}))

vi.mock('@/stores', () => ({
  useAppStore: () => appStore,
  useAuthStore: () => authStore,
  useOnboardingStore: () => onboardingStore,
}))

vi.mock('@/stores/adminSettings', () => ({
  useAdminSettingsStore: () => adminSettingsStore,
}))

vi.mock('vue-router', () => ({
  useRouter: () => ({ push: vi.fn() }),
  useRoute: () => ({ name: 'Dashboard', path: '/dashboard', params: {}, meta: {} }),
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
      locale: { value: 'en' },
    }),
  }
})

const RouterLinkStub = {
  props: ['to'],
  template: '<a :href="typeof to === \'string\' ? to : to?.path"><slot /></a>',
}

const commonMountOptions = () => ({
  global: {
    mocks: {
      $t: (key: string) => key,
    },
    stubs: {
      RouterLink: RouterLinkStub,
      'router-link': RouterLinkStub,
      LocaleSwitcher: true,
      SubscriptionProgressMini: true,
      AnnouncementBell: true,
      Icon: true,
    },
  },
})

const dir = dirname(fileURLToPath(import.meta.url))
const headerSource = readFileSync(resolve(dir, '../AppHeader.vue'), 'utf8')
const homeViewSource = readFileSync(resolve(dir, '../../../views/HomeView.vue'), 'utf8')
const keyUsageViewSource = readFileSync(resolve(dir, '../../../views/KeyUsageView.vue'), 'utf8')

const validCases = [
  { input: 'https://docs.example.com', expected: 'https://docs.example.com/' },
  { input: 'http://example.com/docs', expected: 'http://example.com/docs' },
  { input: 'HTTP://example.com', expected: 'http://example.com/' },
]

const invalidCases = [
  'javascript:alert(1)',
  'JAVASCRIPT:alert(1)',
  'data:text/html,<script>alert(1)</script>',
  'vbscript:msgbox(1)',
  '   ',
  '',
]

function findDocLinks(wrapper: ReturnType<typeof mount>) {
  return wrapper.findAll('a').filter((a) => {
    const text = a.text()
    const title = a.attributes('title') || ''
    return (
      text.includes('nav.docs') ||
      text.includes('home.docs') ||
      title === 'home.viewDocs'
    )
  })
}

function assertNoDangerousHref(wrapper: ReturnType<typeof mount>) {
  const dangerous = wrapper.findAll('a').filter((a) => {
    const href = (a.attributes('href') || '').trim()
    return /^(javascript|data|vbscript):/i.test(href)
  })
  expect(dangerous).toHaveLength(0)
}

describe('doc_url sanitization (source checks)', () => {
  it('AppHeader imports and applies sanitizeUrl to docUrl', () => {
    expect(headerSource).toContain("import { sanitizeUrl } from '@/utils/url'")
    expect(headerSource).toContain('sanitizeUrl(appStore.docUrl)')
  })

  it('HomeView imports and applies sanitizeUrl to docUrl', () => {
    expect(homeViewSource).toContain("import { sanitizeUrl } from '@/utils/url'")
    expect(homeViewSource).toContain(
      'sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl'
    )
  })

  it('KeyUsageView imports and applies sanitizeUrl to docUrl', () => {
    expect(keyUsageViewSource).toContain("import { sanitizeUrl } from '@/utils/url'")
    expect(keyUsageViewSource).toContain(
      'sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl'
    )
  })
})

describe('sanitizeUrl', () => {
  it.each(validCases)('allows valid http/https URL: $input', ({ input, expected }) => {
    expect(sanitizeUrl(input)).toBe(expected)
  })

  it.each(invalidCases)('rejects unsafe or empty URL: %j', (input) => {
    expect(sanitizeUrl(input)).toBe('')
  })
})

describe('doc_url rendering sanitization across AppHeader, HomeView, and KeyUsageView', () => {
  beforeEach(() => {
    localStorage.clear()
    appStore.docUrl = ''
    appStore.cachedPublicSettings = reactive({
      site_name: 'Sub2API',
      site_logo: '',
      site_subtitle: 'AI Gateway',
      doc_url: '',
      home_content: '',
      compact_home_enabled: false,
      model_square_enabled: false,
      custom_menu_items: [],
    })
    authStore.isAuthenticated = false
    authStore.isAdmin = false
    authStore.user = null
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
  })

  describe('AppHeader', () => {
    it.each(validCases)('renders sanitized doc link for $input', ({ input, expected }) => {
      appStore.docUrl = input
      const wrapper = mount(AppHeader, commonMountOptions())
      const docLinks = findDocLinks(wrapper)
      expect(docLinks.length).toBeGreaterThan(0)
      for (const link of docLinks) {
        expect(link.attributes('href')).toBe(expected)
      }
      assertNoDangerousHref(wrapper)
    })

    it.each(invalidCases)('omits doc link and dangerous href for %j', (input) => {
      appStore.docUrl = input
      const wrapper = mount(AppHeader, commonMountOptions())
      expect(findDocLinks(wrapper)).toHaveLength(0)
      assertNoDangerousHref(wrapper)
    })
  })

  describe('HomeView', () => {
    it.each(validCases)(
      'renders sanitized doc links from cachedPublicSettings.doc_url for $input',
      ({ input, expected }) => {
        appStore.cachedPublicSettings!.doc_url = input
        const wrapper = mount(HomeView, commonMountOptions())
        const docLinks = findDocLinks(wrapper)
        expect(docLinks.length).toBeGreaterThan(0)
        for (const link of docLinks) {
          expect(link.attributes('href')).toBe(expected)
        }
        assertNoDangerousHref(wrapper)
      }
    )

    it.each(invalidCases)(
      'omits doc links and dangerous href from cachedPublicSettings.doc_url for %j',
      (input) => {
        appStore.cachedPublicSettings!.doc_url = input
        const wrapper = mount(HomeView, commonMountOptions())
        expect(findDocLinks(wrapper)).toHaveLength(0)
        assertNoDangerousHref(wrapper)
      }
    )

    it('falls back to sanitized appStore.docUrl when cachedPublicSettings is null', () => {
      appStore.cachedPublicSettings = null
      appStore.docUrl = 'javascript:alert(1)'
      const unsafeWrapper = mount(HomeView, commonMountOptions())
      expect(findDocLinks(unsafeWrapper)).toHaveLength(0)
      assertNoDangerousHref(unsafeWrapper)

      appStore.docUrl = 'https://docs.example.com'
      const safeWrapper = mount(HomeView, commonMountOptions())
      const docLinks = findDocLinks(safeWrapper)
      expect(docLinks.length).toBeGreaterThan(0)
      for (const link of docLinks) {
        expect(link.attributes('href')).toBe('https://docs.example.com/')
      }
    })

    it('does not leak dangerous cachedPublicSettings.doc_url even when appStore.docUrl is valid', () => {
      appStore.cachedPublicSettings!.doc_url = 'javascript:alert(1)'
      appStore.docUrl = 'https://docs.example.com'
      const wrapper = mount(HomeView, commonMountOptions())
      expect(findDocLinks(wrapper)).toHaveLength(0)
      assertNoDangerousHref(wrapper)
    })
  })

  describe('KeyUsageView', () => {
    it.each(validCases)(
      'renders sanitized doc links from cachedPublicSettings.doc_url for $input',
      ({ input, expected }) => {
        appStore.cachedPublicSettings!.doc_url = input
        const wrapper = mount(KeyUsageView, commonMountOptions())
        const docLinks = findDocLinks(wrapper)
        expect(docLinks.length).toBeGreaterThan(0)
        for (const link of docLinks) {
          expect(link.attributes('href')).toBe(expected)
        }
        assertNoDangerousHref(wrapper)
      }
    )

    it.each(invalidCases)(
      'omits doc links and dangerous href from cachedPublicSettings.doc_url for %j',
      (input) => {
        appStore.cachedPublicSettings!.doc_url = input
        const wrapper = mount(KeyUsageView, commonMountOptions())
        expect(findDocLinks(wrapper)).toHaveLength(0)
        assertNoDangerousHref(wrapper)
      }
    )

    it('falls back to sanitized appStore.docUrl when cachedPublicSettings is null', () => {
      appStore.cachedPublicSettings = null
      appStore.docUrl = 'data:text/html,<script>alert(1)</script>'
      const unsafeWrapper = mount(KeyUsageView, commonMountOptions())
      expect(findDocLinks(unsafeWrapper)).toHaveLength(0)
      assertNoDangerousHref(unsafeWrapper)

      appStore.docUrl = 'http://example.com/docs'
      const safeWrapper = mount(KeyUsageView, commonMountOptions())
      const docLinks = findDocLinks(safeWrapper)
      expect(docLinks.length).toBeGreaterThan(0)
      for (const link of docLinks) {
        expect(link.attributes('href')).toBe('http://example.com/docs')
      }
    })

    it('does not leak dangerous cachedPublicSettings.doc_url even when appStore.docUrl is valid', () => {
      appStore.cachedPublicSettings!.doc_url = 'vbscript:msgbox(1)'
      appStore.docUrl = 'https://docs.example.com'
      const wrapper = mount(KeyUsageView, commonMountOptions())
      expect(findDocLinks(wrapper)).toHaveLength(0)
      assertNoDangerousHref(wrapper)
    })
  })
})
