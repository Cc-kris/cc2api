import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, ref } from 'vue'
import { createI18n } from 'vue-i18n'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

const { fetchUpstreamModels, syncUpstreamModels } = vi.hoisted(() => ({
  fetchUpstreamModels: vi.fn(),
  syncUpstreamModels: vi.fn(),
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError: vi.fn(),
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      fetchUpstreamModels,
    },
  },
}))

vi.mock('@/api/admin/accounts', () => ({
  accountsAPI: { syncUpstreamModels },
  getAntigravityDefaultModelMapping: vi.fn(),
}))

import GrokModelRestrictionEditor from '../GrokModelRestrictionEditor.vue'

const wrappers: Array<VueWrapper<unknown>> = []

function mountEditor(options: {
  locale: 'en' | 'zh'
  accountId?: number
  mode?: 'whitelist' | 'mapping'
  allowed?: string[]
  rows?: Array<{ from: string; to: string }>
}) {
  const i18n = createI18n({ legacy: false, locale: options.locale, messages: { en, zh } })
  const Host = defineComponent({
    components: { GrokModelRestrictionEditor },
    setup() {
      const mode = ref<'whitelist' | 'mapping'>(options.mode ?? 'mapping')
      const allowed = ref<string[]>(options.allowed ?? [])
      const rows = ref<Array<{ from: string; to: string }>>(options.rows ?? [])
      const requestVersion = ref(0)
      const presets = [{ label: 'grok-4.7-very-long-preset-alias', from: 'grok-4.7-very-long-preset-alias', to: 'grok-4.7', color: 'bg-gray-100 text-gray-800' }]
      return { mode, allowed, rows, requestVersion, presets, accountId: options.accountId ?? 9 }
    },
    template: `
      <GrokModelRestrictionEditor
        v-model:mode="mode"
        v-model:allowed="allowed"
        v-model:rows="rows"
        :account-id="accountId"
        :request-version="requestVersion"
        :presets="presets"
      />
    `,
  })
  const wrapper = mount(Host, {
    attachTo: document.body,
    global: {
      plugins: [i18n],
      stubs: { Icon: true, ModelIcon: true },
    },
  }) as unknown as VueWrapper<unknown>
  wrappers.push(wrapper)
  return wrapper
}

describe('AC68: GrokModelRestrictionEditor accessibility, responsive overflow, and keyboard semantics', () => {
  beforeEach(() => {
    fetchUpstreamModels.mockReset()
    syncUpstreamModels.mockReset()
  })

  afterEach(() => {
    while (wrappers.length) wrappers.pop()?.unmount()
  })

  it.each([
    {
      locale: 'en' as const,
      rowLegend1: 'Mapping 1',
      rowLegend2: 'Mapping 2',
      removeRow1: 'Remove mapping 1',
      addUpstreamLabel: 'Add upstream models to mappings',
      syncWhitelistLabel: 'Sync upstream supported models',
      removeChipLabel: (m: string) => `Remove ${m}`,
    },
    {
      locale: 'zh' as const,
      rowLegend1: '映射 1',
      rowLegend2: '映射 2',
      removeRow1: '移除映射 1',
      addUpstreamLabel: '将上游模型添加到映射',
      syncWhitelistLabel: '同步上游支持的模型',
      removeChipLabel: (m: string) => `移除 ${m}`,
    },
  ])('enforces stable unique keys, long-ID overflow protection, aria-pressed, labels, Label-in-Name, and high-contrast delete controls in $locale', async ({
    locale,
    rowLegend1,
    rowLegend2,
    removeRow1,
    addUpstreamLabel,
    syncWhitelistLabel,
    removeChipLabel,
  }) => {
    const longId = 'grok-4.7-experimental-super-long-model-identifier-without-spaces-0123456789abcdef0123456789abcdef'
    const wrapper = mountEditor({
      locale,
      mode: 'mapping',
      allowed: [longId],
      rows: [
        { from: longId, to: longId },
        { from: longId, to: longId }, // Intentional duplicate IDs to verify row key stability
      ],
    })
    await flushPromises()

    // Mode buttons: aria-pressed + aria-controls pointing to real panels + touch target min-h-11
    const whitelistBtn = wrapper.get('[data-testid=grok-mode-whitelist]')
    const mappingBtn = wrapper.get('[data-testid=grok-mode-mapping]')
    expect(whitelistBtn.attributes('aria-pressed')).toBe('false')
    expect(mappingBtn.attributes('aria-pressed')).toBe('true')
    expect(wrapper.find(`#${whitelistBtn.attributes('aria-controls')}`).exists()).toBe(true)
    expect(wrapper.find(`#${mappingBtn.attributes('aria-controls')}`).exists()).toBe(true)
    expect(mappingBtn.classes()).toContain('min-h-11')

    // Duplicate & long-ID mapping rows: unique stable input IDs, bound labels, overflow protection, contrast classes
    const rowFieldsets = wrapper.findAll('[data-testid=grok-mapping-row]')
    expect(rowFieldsets).toHaveLength(2)
    expect(rowFieldsets[0].get('legend').text()).toBe(rowLegend1)
    expect(rowFieldsets[1].get('legend').text()).toBe(rowLegend2)

    const inputs = wrapper.findAll<HTMLInputElement>('[data-testid=grok-mapping-row] input')
    const ids = inputs.map(input => input.attributes('id'))
    expect(new Set(ids).size).toBe(4)
    for (const input of inputs) {
      expect(input.classes()).toContain('min-w-0')
      expect(wrapper.find(`label[for="${input.attributes('id')}"]`).exists()).toBe(true)
    }

    // Delete icon button: localized aria-label, WCAG AA contrast classes (red-700 / dark:red-300), decorative icon hidden
    const removeButtons = wrapper.findAll('[data-testid=grok-remove-mapping]')
    expect(removeButtons[0].attributes('aria-label')).toBe(removeRow1)
    expect(removeButtons[0].classes()).toContain('text-red-700')
    expect(removeButtons[0].classes()).toContain('dark:text-red-300')
    expect(removeButtons[0].get('icon-stub').attributes('aria-hidden')).toBe('true')

    // Label-in-Name for add-upstream button: visible text is the accessible name (no mismatched aria-label)
    const addUpstreamBtn = wrapper.get('[data-testid=grok-add-upstream-mappings]')
    expect(addUpstreamBtn.text().trim()).toBe(addUpstreamLabel)
    expect(addUpstreamBtn.attributes('aria-label')).toBeUndefined()

    // Switch to whitelist mode and check long-ID chip wrapping, remove aria-label, keyboard Escape, and sync Label-in-Name
    await whitelistBtn.trigger('click')
    expect(whitelistBtn.attributes('aria-pressed')).toBe('true')
    expect(mappingBtn.attributes('aria-pressed')).toBe('false')

    const whitelistPanel = wrapper.get('[data-testid=grok-whitelist-panel]')
    const chipText = whitelistPanel.findAll('span').find(s => s.element.children.length === 0 && s.text() === longId)
    expect(chipText?.classes()).toContain('break-all')
    expect(chipText?.classes()).toContain('min-w-0')

    const syncBtn = whitelistPanel.findAll('button').find(b => b.text().trim() === syncWhitelistLabel)
    expect(syncBtn).toBeTruthy()
    expect(syncBtn!.attributes('aria-label')).toBeUndefined()

    const dropdownToggle = whitelistPanel.get<HTMLButtonElement>('button[aria-expanded]')
    expect(dropdownToggle.attributes('aria-expanded')).toBe('false')
    await dropdownToggle.trigger('click')
    expect(dropdownToggle.attributes('aria-expanded')).toBe('true')
    const listEl = whitelistPanel.get(`#${dropdownToggle.attributes('aria-controls')}`)
    await listEl.trigger('keydown.esc')
    expect(dropdownToggle.attributes('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(dropdownToggle.element)

    const removeChipBtn = whitelistPanel.get(`button[aria-label="${removeChipLabel(longId)}"]`)
    await removeChipBtn.trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(dropdownToggle.element)
    expect(whitelistPanel.find(`button[aria-label="${removeChipLabel(longId)}"]`).exists()).toBe(false)
  })

  it('invalidates an in-flight upstream mapping fetch when switching to whitelist mode so a late failure never pollutes status', async () => {
    let rejectFetch!: (err: Error) => void
    fetchUpstreamModels.mockReturnValueOnce(new Promise((_resolve, reject) => { rejectFetch = reject }))

    const wrapper = mountEditor({ locale: 'en', mode: 'mapping', rows: [{ from: 'a', to: 'b' }] })
    await wrapper.get('[data-testid=grok-add-upstream-mappings]').trigger('click')
    expect(wrapper.get('[data-testid=grok-add-upstream-mappings]').attributes('aria-disabled')).toBe('true')

    await wrapper.get('[data-testid=grok-mode-whitelist]').trigger('click')
    rejectFetch(new Error('network error'))
    await flushPromises()

    await wrapper.get('[data-testid=grok-mode-mapping]').trigger('click')
    expect(wrapper.get('[data-testid=grok-add-upstream-mappings]').attributes('aria-disabled')).toBe('false')
    expect(wrapper.get('[role="status"]').text()).toBe('')
  })
})
