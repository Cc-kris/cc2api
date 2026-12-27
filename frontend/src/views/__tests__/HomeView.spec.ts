import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { reactive } from 'vue'
import HomeView from '../HomeView.vue'

const { authStore, appStore } = vi.hoisted(() => ({
  authStore: {
    isAuthenticated: false,
    isAdmin: false,
    user: null as { email: string } | null,
    checkAuth: vi.fn(),
  },
  appStore: {
    siteName: 'Sub2API',
    siteLogo: '',
    docUrl: 'https://docs.example.com',
    publicSettingsLoaded: true,
    cachedPublicSettings: {
      site_name: 'Sub2API',
      site_logo: '',
      site_subtitle: 'AI Gateway',
      doc_url: 'https://docs.example.com',
      home_content: '',
      compact_home_enabled: false,
      model_square_enabled: true,
    },
    fetchPublicSettings: vi.fn(),
  },
}))

vi.mock('@/stores', () => ({
  useAuthStore: () => authStore,
  useAppStore: () => appStore,
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

const RouterLinkStub = {
  props: ['to'],
  template: '<a :href="typeof to === \'string\' ? to : to.path"><slot /></a>',
}

function mountHome() {
  return mount(HomeView, {
    global: {
      stubs: {
        RouterLink: RouterLinkStub,
        'router-link': RouterLinkStub,
        LocaleSwitcher: true,
        Icon: true,
      },
    },
  })
}

describe('HomeView compact mode and Model Square entry', () => {
  beforeEach(() => {
    reactive(appStore.cachedPublicSettings)
    authStore.isAuthenticated = false
    authStore.isAdmin = false
    authStore.user = null
    appStore.cachedPublicSettings.home_content = ''
    appStore.cachedPublicSettings.compact_home_enabled = false
    appStore.cachedPublicSettings.model_square_enabled = true
    vi.stubGlobal('matchMedia', () => ({
      matches: false,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }))
  })

  it('renders the full default home page when compact_home_enabled is false', () => {
    const wrapper = mountHome()
    expect(wrapper.find('[data-testid="compact-home"]').exists()).toBe(false)
    expect(wrapper.find('.terminal-container').exists()).toBe(true)
    expect(wrapper.find('[data-testid="home-model-square-link"]').attributes('href')).toBe('/model-square')
  })

  it('renders the compact home page when compact_home_enabled is true and home_content is blank', () => {
    appStore.cachedPublicSettings.home_content = '   '
    appStore.cachedPublicSettings.compact_home_enabled = true
    const wrapper = mountHome()

    expect(wrapper.find('[data-testid="compact-home"]').exists()).toBe(true)
    expect(wrapper.find('.terminal-container').exists()).toBe(false)
    expect(wrapper.text()).toContain('home.login')
    expect(wrapper.find('[data-testid="home-model-square-link"]').attributes('href')).toBe('/model-square')
  })

  it('shows dashboard CTA in compact home when authenticated', () => {
    appStore.cachedPublicSettings.compact_home_enabled = true
    authStore.isAuthenticated = true
    authStore.isAdmin = false
    authStore.user = { email: 'user@example.com' }
    const wrapper = mountHome()

    expect(wrapper.find('[data-testid="compact-home"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('home.goToDashboard')
    expect(wrapper.find('a[href="/dashboard"]').exists()).toBe(true)
  })

  it('gives non-empty home_content priority over compact_home_enabled', () => {
    appStore.cachedPublicSettings.compact_home_enabled = true
    appStore.cachedPublicSettings.home_content = '<div data-testid="custom-html-home">Custom</div>'
    const wrapper = mountHome()

    expect(wrapper.find('[data-testid="custom-html-home"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="compact-home"]').exists()).toBe(false)
  })

  it('hides the Model Square link when model_square_enabled is false', () => {
    appStore.cachedPublicSettings.model_square_enabled = false
    const wrapper = mountHome()
    expect(wrapper.find('[data-testid="home-model-square-link"]').exists()).toBe(false)
  })
})
