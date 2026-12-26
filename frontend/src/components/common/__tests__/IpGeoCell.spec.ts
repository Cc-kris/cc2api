import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import IpGeoCell from '../IpGeoCell.vue'
import { clearIpGeoCache } from '@/utils/ipGeoLookup'

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string) => key }),
  }
})

describe('IpGeoCell', () => {
  const fetchMock = vi.fn()

  beforeEach(() => {
    vi.stubGlobal('fetch', fetchMock)
    fetchMock.mockReset()
    clearIpGeoCache()
  })

  it('renders nothing and never fetches when disabled', () => {
    const wrapper = mount(IpGeoCell, {
      props: { ip: '8.8.8.8', enabled: false },
    })
    expect(wrapper.find('[data-testid="ip-geo-fetch"]').exists()).toBe(false)
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('shows private label directly without making external requests', () => {
    const wrapper = mount(IpGeoCell, {
      props: { ip: '10.0.0.1', enabled: true },
    })
    expect(wrapper.find('[data-testid="ip-geo-private"]').text()).toBe('admin.usage.ipGeo.privateAddress')
    expect(wrapper.find('[data-testid="ip-geo-fetch"]').exists()).toBe(false)
    expect(fetchMock).not.toHaveBeenCalled()
  })

  it('fetches public IP, renders safe detail link with noopener noreferrer, and retries on failure', async () => {
    fetchMock.mockResolvedValueOnce({ ok: false, status: 503 })
    const wrapper = mount(IpGeoCell, {
      props: { ip: '8.8.8.8', enabled: true },
    })

    await wrapper.get('[data-testid="ip-geo-fetch"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="ip-geo-error"]').exists()).toBe(true)

    fetchMock.mockResolvedValueOnce({
      ok: true,
      json: async () => ({ ip: '8.8.8.8', country: 'US', city: 'Mountain View' }),
    })
    await wrapper.get('[data-testid="ip-geo-retry"]').trigger('click')
    await flushPromises()

    const link = wrapper.get('[data-testid="ip-geo-label"]')
    expect(link.text()).toContain('US')
    expect(link.attributes('target')).toBe('_blank')
    expect(link.attributes('rel')).toBe('noopener noreferrer')
    expect(wrapper.find('[data-testid="ip-geo-refresh"]').exists()).toBe(true)
  })

  it('ignores in-flight lookup response after ip prop changes to another IP', async () => {
    let resolveIpA: (value: Response) => void = () => {}
    fetchMock.mockReturnValueOnce(new Promise((resolve) => { resolveIpA = resolve }))

    const wrapper = mount(IpGeoCell, {
      props: { ip: '1.1.1.1', enabled: true },
    })

    await wrapper.get('[data-testid="ip-geo-fetch"]').trigger('click')
    expect(wrapper.find('[data-testid="ip-geo-loading"]').exists()).toBe(true)

    await wrapper.setProps({ ip: '8.8.4.4' })
    expect(wrapper.find('[data-testid="ip-geo-fetch"]').exists()).toBe(true)
    expect(wrapper.find('[data-testid="ip-geo-loading"]').exists()).toBe(false)

    resolveIpA({
      ok: true,
      json: async () => ({ ip: '1.1.1.1', country: 'Australia', city: 'Sydney' }),
    } as Response)
    await flushPromises()

    expect(wrapper.find('[data-testid="ip-geo-label"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('Australia')
    expect(wrapper.text()).not.toContain('Sydney')
  })

  it('ignores in-flight lookup response after enabled flips to false', async () => {
    let resolveLookup: (value: Response) => void = () => {}
    fetchMock.mockReturnValueOnce(new Promise((resolve) => { resolveLookup = resolve }))

    const wrapper = mount(IpGeoCell, {
      props: { ip: '9.9.9.9', enabled: true },
    })

    await wrapper.get('[data-testid="ip-geo-fetch"]').trigger('click')
    expect(wrapper.find('[data-testid="ip-geo-loading"]').exists()).toBe(true)

    await wrapper.setProps({ enabled: false })
    resolveLookup({
      ok: true,
      json: async () => ({ ip: '9.9.9.9', country: 'Switzerland', city: 'Zurich' }),
    } as Response)
    await flushPromises()

    const setupState = (wrapper.vm as any).$?.setupState
    expect(setupState.status).toBe('idle')
    expect(setupState.geoData).toBeNull()
    expect(wrapper.find('[data-testid="ip-geo-label"]').exists()).toBe(false)
  })
})
