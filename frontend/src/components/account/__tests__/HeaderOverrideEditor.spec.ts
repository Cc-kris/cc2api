import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import HeaderOverrideEditor from '../HeaderOverrideEditor.vue'
import { getHeaderOverrideTemplate, type HeaderOverrideRow } from '../credentialsBuilder'

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

function mountEditor(rows: HeaderOverrideRow[]) {
  const wrapper = mount(HeaderOverrideEditor, {
    props: { platform: 'openai', rows },
    global: { stubs: { HeaderOverrideJsonTools: true } }
  })
  const button = wrapper.findAll('button').find(btn =>
    btn.text().includes('admin.accounts.headerOverride.fillTemplate')
  )!
  return { wrapper, button }
}

describe('HeaderOverrideEditor', () => {
  it('fills from zero rows without submitting the form', async () => {
    const { wrapper, button } = mountEditor([])
    expect(button.isVisible()).toBe(true)
    expect(button.attributes('type')).toBe('button')
    await button.trigger('click')
    expect(wrapper.emitted('update:rows')).toEqual([[getHeaderOverrideTemplate('openai')]])
  })

  it('preserves edits, drops only blank rows and appends missing names once', async () => {
    const keep = [
      { name: ' USER-Agent ', value: 'custom' },
      { name: 'X-Extra', value: '' },
      { name: '', value: 'unfinished' }
    ]
    const { wrapper, button } = mountEditor([{ name: ' ', value: ' ' }, ...keep])
    const expected = [...keep, ...getHeaderOverrideTemplate('openai').slice(1)]
    await button.trigger('click')
    expect(wrapper.emitted('update:rows')?.[0]).toEqual([expected])
    await wrapper.setProps({ rows: expected })
    await button.trigger('click')
    expect(wrapper.emitted('update:rows')?.[1]).toEqual([expected])
  })
})
