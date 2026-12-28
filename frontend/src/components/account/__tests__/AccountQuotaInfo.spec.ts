import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountQuotaInfo from '../AccountQuotaInfo.vue'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => {
      const dict: Record<string, string> = {
        'admin.accounts.gemini.quotaPolicy.thirdPartyApiKey': 'Third-party API Key',
        'admin.accounts.gemini.rateLimit.unlimited': 'Unlimited'
      }
      return dict[key] ?? key
    }
  })
}))

describe('AccountQuotaInfo', () => {
  it('distinguishes third-party Gemini API key accounts from AI Studio', () => {
    const wrapper = mount(AccountQuotaInfo, {
      props: {
        account: {
          id: 1,
          platform: 'gemini',
          type: 'apikey',
          credentials: { base_url: 'https://relay.example.com', tier_id: 'aistudio_free' }
        } as any
      }
    })
    expect(wrapper.text()).toContain('Third-party API Key')
    expect(wrapper.text()).not.toContain('AI Studio Free Tier')
  })

  it('keeps AI Studio label for official Gemini API key accounts', () => {
    const wrapper = mount(AccountQuotaInfo, {
      props: {
        account: {
          id: 2,
          platform: 'gemini',
          type: 'apikey',
          credentials: { base_url: 'https://generativelanguage.googleapis.com', tier_id: 'aistudio_paid' }
        } as any
      }
    })
    expect(wrapper.text()).toContain('AI Studio Pay-as-you-go')
  })
})
