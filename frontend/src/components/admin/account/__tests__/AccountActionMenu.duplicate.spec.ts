import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import AccountActionMenu from '../AccountActionMenu.vue'
import type { Account } from '@/types'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const account = { id: 3, name: 'Source', platform: 'openai', type: 'apikey', status: 'active', schedulable: true } as unknown as Account
const anchorRect = { top: 10, bottom: 30, left: 10, right: 100, width: 90, height: 20 } as DOMRect

describe('AccountActionMenu duplicate action', () => {
  it('emits duplicate with the account and then closes the menu', async () => {
    const wrapper = mount(AccountActionMenu, {
      props: { show: true, account, anchorRect },
      global: { stubs: { teleport: true } },
    })

    const button = wrapper.findAll('button').find(item => item.text().includes('admin.accounts.duplicate'))
    expect(button).toBeDefined()
    await button!.trigger('click')

    expect(wrapper.emitted('duplicate')).toEqual([[account]])
    expect(wrapper.emitted('close')).toBeTruthy()
  })
})
