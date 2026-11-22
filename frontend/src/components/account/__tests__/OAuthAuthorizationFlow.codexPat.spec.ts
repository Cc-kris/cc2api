import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { createPinia } from 'pinia'

// Synthetic fixture only. This value is not a real credential.
const SYNTHETIC_PAT = 'at-synthetic-flow-fixture-0000'

vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key })
}))

import OAuthAuthorizationFlow from '../OAuthAuthorizationFlow.vue'

function mountFlow(overrides: Record<string, unknown> = {}) {
  return mount(OAuthAuthorizationFlow, {
    props: {
      addMethod: 'oauth',
      platform: 'openai',
      showCodexPatOption: true,
      initialInputMethod: 'codex_pat',
      ...overrides
    },
    global: { plugins: [createPinia()], stubs: { Icon: true } }
  })
}

describe('OAuthAuthorizationFlow Codex PAT control (mounted)', () => {
  it('renders the PAT radio only when the parent enables it', () => {
    const on = mountFlow()
    expect(on.find('input[value="codex_pat"]').exists()).toBe(true)
    on.unmount()

    const off = mountFlow({ showCodexPatOption: false, initialInputMethod: 'manual' })
    expect(off.find('input[value="codex_pat"]').exists()).toBe(false)
    off.unmount()
  })

  it('keeps the submit button disabled until a non-blank token is typed', async () => {
    const wrapper = mountFlow()
    const textarea = wrapper.get<HTMLTextAreaElement>('textarea')
    const button = wrapper.get('button.btn-primary')

    expect(button.attributes('disabled')).toBeDefined()
    await textarea.setValue('   ')
    expect(button.attributes('disabled')).toBeDefined()

    await textarea.setValue(`  ${SYNTHETIC_PAT}  `)
    expect(button.attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })

  it('emits import-codex-pat once with the trimmed token when submitted', async () => {
    const wrapper = mountFlow()
    await wrapper.get('textarea').setValue(`  ${SYNTHETIC_PAT}\n`)
    await wrapper.get('button.btn-primary').trigger('click')

    const emitted = wrapper.emitted('import-codex-pat')
    expect(emitted).toHaveLength(1)
    expect(emitted![0]).toEqual([SYNTHETIC_PAT])
    wrapper.unmount()
  })

  it('does not emit a second submit while the parent reports a request in flight', async () => {
    const wrapper = mountFlow()
    await wrapper.get('textarea').setValue(SYNTHETIC_PAT)
    await wrapper.setProps({ loading: true })

    const button = wrapper.get('button.btn-primary')
    expect(button.attributes('disabled')).toBeDefined()
    await button.trigger('click')
    // Bypass the disabled attribute to prove the handler itself also refuses.
    ;(wrapper.vm as any).handleImportCodexPAT()
    expect(wrapper.emitted('import-codex-pat')).toBeUndefined()

    await wrapper.setProps({ loading: false })
    ;(wrapper.vm as any).handleImportCodexPAT()
    expect(wrapper.emitted('import-codex-pat')).toHaveLength(1)
    wrapper.unmount()
  })

  it('clears the PAT input through the exposed reset without touching other inputs', async () => {
    const wrapper = mountFlow()
    await wrapper.get('textarea').setValue(SYNTHETIC_PAT)
    expect((wrapper.vm as any).codexPAT).toBe(SYNTHETIC_PAT)

    ;(wrapper.vm as any).reset()
    await wrapper.vm.$nextTick()

    expect((wrapper.get<HTMLTextAreaElement>('textarea').element as HTMLTextAreaElement).value).toBe('')
    expect((wrapper.vm as any).codexPAT).toBe('')
    expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })
})
