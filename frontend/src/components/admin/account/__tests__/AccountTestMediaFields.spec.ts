import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import AccountTestMediaFields from '../AccountTestMediaFields.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const png = 'iVBORw0KGgoAAAANSUhEUgAAAAgAAAAICAIAAABLbSncAAAAEUlEQVR4nGMw7liFFTEMLQkAwgZZQeqvPaYAAAAASUVORK5CYII='
const file = new File([Uint8Array.from(atob(png), (byte) => byte.charCodeAt(0))], 'fixture.png', { type: 'image/png' })

describe.each([['en', en], ['zh', zh]] as const)('account-test media fields (%s)', (locale, messages) => {
  function setup() {
    const wrapper = mount(AccountTestMediaFields, {
      props: { mode: 'image' },
      global: { plugins: [createI18n({ legacy: false, locale, messages: { [locale]: messages } })] },
    })
    async function select(selected: File) {
      const input = wrapper.get('input[type=file]')
      Object.defineProperty(input.element, 'files', { configurable: true, value: [selected] })
      await input.trigger('change')
    }
    return { wrapper, select }
  }

  it('only serializes the active mode’s selected image and clears canceled or reset files', async () => {
    const { wrapper, select } = setup()
    const payload = { image_data_url: `data:image/png;base64,${png}` }
    expect(wrapper.text()).toContain(messages.admin.accounts.accountTestMedia.imageLabel)
    await select(file)
    await expect.poll(() => wrapper.vm.collect()).toEqual(payload)
    expect(wrapper.get('img').attributes('alt')).toBe(messages.admin.accounts.accountTestMedia.imagePreview)

    await wrapper.get('input[type=file]').trigger('cancel')
    expect(wrapper.vm.collect()).toEqual({})
    expect(wrapper.find('img').exists()).toBe(false)
    await select(file)
    await expect.poll(() => wrapper.vm.collect()).toEqual(payload)

    await wrapper.setProps({ mode: 'video' })
    expect(wrapper.text()).toContain(messages.admin.accounts.accountTestMedia.firstFrameLabel)
    expect(wrapper.vm.collect()).toEqual({})
    expect(wrapper.find('input[type=url]').exists()).toBe(false)
    await select(file)
    await expect.poll(() => wrapper.vm.collect()).toEqual(payload)
    wrapper.vm.reset()
    expect(wrapper.vm.collect()).toEqual({})
    await wrapper.setProps({ mode: 'other' })
    expect(wrapper.find('input').exists()).toBe(false)
    expect(wrapper.vm.collect()).toEqual({})
    wrapper.unmount()
  })

  it('blocks unsupported MIME or oversize files and does not reuse an older image', async () => {
    const { wrapper, select } = setup()
    await select(file)
    await expect.poll(() => wrapper.vm.collect()).toHaveProperty('image_data_url')
    await select(new File(['<svg/>'], 'unsupported.svg', { type: 'image/svg+xml' }))
    expect(wrapper.get('[role=alert]').text()).toBe(messages.admin.accounts.accountTestMedia.imageInvalid)
    expect(wrapper.vm.collect()).toBeNull()
    expect(wrapper.find('img').exists()).toBe(false)
    await select(new File([new Uint8Array(4 * 1024 * 1024 + 1)], 'large.png', { type: 'image/png' }))
    expect(wrapper.get('[role=alert]').text()).toBe(messages.common.uploadFileTooLarge.replace('{size}', '4096.0').replace('{max}', '4096'))
    expect(wrapper.vm.collect()).toBeNull()
    await wrapper.findAll('button').at(1)!.trigger('click')
    expect(wrapper.vm.collect()).toEqual({})
    wrapper.unmount()
  })
})
