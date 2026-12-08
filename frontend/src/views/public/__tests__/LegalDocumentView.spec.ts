import { beforeEach, describe, expect, it, vi } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import LegalDocumentView from '../LegalDocumentView.vue'
import { useAppStore } from '@/stores/app'

vi.mock('vue-router', () => ({
  useRoute: () => ({ params: { documentId: 'terms' } }),
  RouterLink: {
    template: '<a><slot /></a>',
  },
}))

describe('LegalDocumentView', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
  })

  it('renders brand skeleton before public settings arrive and shows brand once loaded', async () => {
    const appStore = useAppStore()
    let resolveSettings!: (value: any) => void
    vi.spyOn(appStore, 'fetchPublicSettings').mockImplementation(
      () =>
        new Promise((resolve) => {
          resolveSettings = resolve
        }),
    )

    const wrapper = mount(LegalDocumentView, {
      global: {
        stubs: { Icon: true },
      },
    })

    // Before public settings arrive, skeleton placeholders are rendered instead of default logo/name
    expect(wrapper.find('header img').exists()).toBe(false)
    expect(wrapper.findAll('header .animate-pulse').length).toBe(2)

    const loaded = {
      site_name: 'Custom Brand',
      site_logo: '/custom-logo.png',
      login_agreement_documents: [
        { id: 'terms', title: 'Terms of Service', content_md: 'Hello terms' },
      ],
    } as any
    appStore.cachedPublicSettings = loaded
    resolveSettings(loaded)
    await flushPromises()

    const img = wrapper.find('header img')
    expect(img.exists()).toBe(true)
    expect(img.attributes('src')).toBe('/custom-logo.png')
    expect(wrapper.find('header').text()).toContain('Custom Brand')
    wrapper.unmount()
  })
})
