import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import AccountUpstreamLink from '../AccountUpstreamLink.vue'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import type { Account } from '@/types'

const mountLink = (type: Account['type'], base_url: unknown, locale = 'en') => mount(AccountUpstreamLink, {
  props: { account: { id: 21, type, credentials: { base_url } } as Account },
  global: { plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })] }
})

describe('AccountUpstreamLink (V09-AC42)', () => {
  it.each(['en', 'zh'])('only exposes the normalized origin with safe window attributes (%s)', locale => {
    const wrapper = mountLink('apikey', 'https://user:secret@a.example.com:443/v1?x=1#key', locale)
    const link = wrapper.get('a')
    expect(link.attributes('href')).toBe('https://a.example.com')
    expect(link.attributes('title')).toBe('https://a.example.com')
    expect(link.attributes('target')).toBe('_blank')
    expect(link.attributes('rel')).toBe('noopener noreferrer')
    expect(link.attributes('aria-label')).toContain(locale === 'zh' ? zh.admin.accounts.openUpstreamSite : en.admin.accounts.openUpstreamSite)
    expect(wrapper.html()).not.toContain('secret')
    expect(wrapper.html()).not.toContain('?x=1')
    wrapper.unmount()
  })

  it.each([
    'javascript:alert(1)', 'data:text/html,hello', 'file:///etc/passwd', 'ftp://example.com',
    '//example.com/v1', '/relative', 'https://', 'not a URL', '', null, undefined, 123,
    'java\nscript:alert(1)'
  ])('does not render unsafe or invalid URL %j', value => {
    const wrapper = mountLink('apikey', value)
    expect(wrapper.find('a').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each(['oauth', 'setup-token', 'service_account'] as const)('does not expose an upstream link for %s', type => {
    const wrapper = mountLink(type, 'https://a.example.com/v1')
    expect(wrapper.find('a').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps explicit non-default ports and supports the sanitizer HTTP scheme', () => {
    const wrapper = mountLink('apikey', ' http://a.example.com:8080/v1 ')
    expect(wrapper.get('a').attributes('href')).toBe('http://a.example.com:8080')
    wrapper.unmount()
  })
})
