import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { createI18n } from 'vue-i18n'
import ImageUpload from '../ImageUpload.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

describe.each([['en', en], ['zh', zh]] as const)('ImageUpload (%s)', (locale, messages) => {
  function setup(props = {}) {
    return mount(ImageUpload, {
      props: { modelValue: '', ...props },
      global: { plugins: [createI18n({ legacy: false, locale, messages: { [locale]: messages } })] },
    })
  }

  it('labels, cancels and reselects the same file, then clears the preview and filename', async () => {
    const wrapper = setup()
    const input = wrapper.get('input[type=file]')
    expect(wrapper.get('button').text()).toBe(messages.common.chooseImageFile)
    expect(wrapper.get('[role=status]').text()).toBe(messages.common.noFileSelected)
    const file = new File([new Uint8Array([137, 80, 78, 71])], 'sample.png', { type: 'image/png' })
    Object.defineProperty(input.element, 'files', { configurable: true, value: [file] })

    await input.trigger('change')
    await input.trigger('cancel')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()

    await input.trigger('change')
    await expect.poll(() => wrapper.emitted('update:modelValue')?.length).toBe(1)
    const value = wrapper.emitted<[string]>('update:modelValue')![0][0]
    expect(value).toMatch(/^data:image\/png;base64,/)
    await wrapper.setProps({ modelValue: value })
    expect(wrapper.get('[role=status]').text()).toBe(messages.common.selectedFile.replace('{name}', file.name))
    expect(wrapper.get('img').attributes('src')).toBe(value)

    await input.trigger('change')
    await expect.poll(() => wrapper.emitted('update:modelValue')?.length).toBe(2)
    await wrapper.findAll('button').at(1)!.trigger('click')
    expect(wrapper.emitted('update:modelValue')?.at(-1)).toEqual([''])
    await wrapper.setProps({ modelValue: '' })
    expect(wrapper.get('[role=status]').text()).toBe(messages.common.noFileSelected)
    expect(wrapper.find('img').exists()).toBe(false)
    wrapper.unmount()
  })

  it('rejects wrong MIME and oversize files without replacing a configured value', async () => {
    const wrapper = setup({ modelValue: 'data:image/png;base64,VGVzdA==', maxSize: 12 })
    const input = wrapper.get('input[type=file]')
    const choose = async (file: File) => {
      Object.defineProperty(input.element, 'files', { configurable: true, value: [file] })
      await input.trigger('change')
    }
    await choose(new File(['text'], 'fake.png', { type: 'text/plain' }))
    expect(wrapper.get('[role=alert]').text()).toBe(messages.common.imageFileRequired)
    await choose(new File([new Uint8Array(13)], 'large.png', { type: 'image/png' }))
    expect(wrapper.get('[role=alert]').text()).toBe(messages.common.uploadFileTooLarge.replace('{size}', '0.0').replace('{max}', '0'))
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    expect(wrapper.get('img').attributes('src')).toBe('data:image/png;base64,VGVzdA==')
    wrapper.unmount()
  })
})
