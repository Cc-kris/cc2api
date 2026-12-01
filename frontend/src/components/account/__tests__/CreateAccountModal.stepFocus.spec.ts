import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import en from '@/i18n/locales/en'
import CreateAccountModal from '../CreateAccountModal.vue'

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      create: vi.fn().mockResolvedValue({ id: 1 }),
      fetchUpstreamModels: vi.fn(),
      getGrokMediaEligibility: vi.fn(),
    },
    settings: {
      getWebSearchEmulationConfig: async () => ({ enabled: false }),
      getSettings: async () => ({}),
    },
    tlsFingerprintProfiles: { list: async () => [] },
  },
}))
vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn(),
  getById: vi.fn(),
  syncUpstreamModels: vi.fn(),
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn(), showSuccess: vi.fn() }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isSimpleMode: true }) }))

enableAutoUnmount(afterEach)

const DialogStub = { props: ['show'], template: '<div v-if="show"><slot /><slot name="footer" /></div>' }
// Mirrors the leave transition: the content is still mounted for a tick after
// `show` flips to false, so a focus call here would land on a dying node.
const ClosingDialogStub = { props: ['show'], template: '<div><slot /><slot name="footer" /></div>' }

// The real OAuth child renders platform-specific radios; this double keeps the
// step-2 focus target deterministic without any OAuth network path.
const OAuthFlowStub = {
  template: `<div>
    <input id="step2-manual" type="radio" name="method" value="manual" checked />
    <label for="step2-manual">Manual</label>
    <button id="step2-generate" type="button">Generate</button>
  </div>`,
  methods: { reset() {} },
}

function mountCreateModal(dialogStub: typeof DialogStub = DialogStub) {
  return mount(CreateAccountModal, {
    attachTo: document.body,
    props: { show: true, proxies: [], groups: [] },
    global: {
      plugins: [createI18n({ legacy: false, locale: 'en', fallbackLocale: false, messages: { en } })],
      stubs: {
        BaseDialog: dialogStub,
        Icon: true,
        Select: true,
        ProxySelector: true,
        GroupSelector: true,
        ModelWhitelistSelector: true,
        ProxyAdBanner: true,
        OAuthAuthorizationFlow: OAuthFlowStub,
      },
    },
  })
}

async function openGrokOAuthStepOne(dialogStub: typeof DialogStub = DialogStub) {
  const wrapper = mountCreateModal(dialogStub)
  await flushPromises()
  const grokButton = wrapper.findAll('[data-tour="account-form-platform"] button')
    .find((button) => button.text() === 'Grok')!
  await grokButton.trigger('click')
  const oauthCard = wrapper.findAll('[data-tour="account-form-type"] button')
    .find((button) => button.findAll('span').some((span) => span.text() === 'OAuth'))!
  await oauthCard.trigger('click')
  await wrapper.get('input[data-tour="account-form-name"]').setValue('Synthetic Grok OAuth')
  return wrapper
}

describe('CreateAccountModal step focus management', () => {
  it('moves keyboard focus onto the step-2 method control after Next', async () => {
    const wrapper = await openGrokOAuthStepOne()
    await wrapper.get('form#create-account-form').trigger('submit')
    await flushPromises()

    const target = wrapper.get('#step2-manual').element as HTMLInputElement
    expect(document.activeElement).toBe(target)
    expect(target.checked).toBe(true)
  })

  it('returns focus to the account name field when going back to step 1', async () => {
    const wrapper = await openGrokOAuthStepOne()
    await wrapper.get('form#create-account-form').trigger('submit')
    await flushPromises()
    expect(wrapper.find('form#create-account-form').exists()).toBe(false)

    const backButton = wrapper.findAll('button').find((button) => button.text().trim() === 'Back')!
    await backButton.trigger('click')
    await flushPromises()

    expect(document.activeElement).toBe(wrapper.get('input[data-tour="account-form-name"]').element)
  })

  // Regression: closing the dialog resets the wizard to step 1, and the step-1
  // form is re-rendered while the close transition is still running. The step
  // watcher must not pull focus back into that soon-to-be-removed subtree.
  it('does not focus the dialog while it is closing', async () => {
    const wrapper = await openGrokOAuthStepOne(ClosingDialogStub)
    await wrapper.get('form#create-account-form').trigger('submit')
    await flushPromises()

    const outside = document.createElement('button')
    outside.type = 'button'
    document.body.appendChild(outside)
    outside.focus()

    await wrapper.setProps({ show: false })
    await flushPromises()
    await flushPromises()

    expect(document.activeElement).toBe(outside)
    outside.remove()
  })
})
