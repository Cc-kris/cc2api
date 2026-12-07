import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import AdminAccessKeysSettings from '../AdminAccessKeysSettings.vue'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'

const mocks = vi.hoisted(() => ({
  listAdminAccessKeys: vi.fn(),
  createAdminAccessKey: vi.fn(),
  updateAdminAccessKey: vi.fn(),
  rotateAdminAccessKey: vi.fn(),
  revokeAdminAccessKey: vi.fn(),
  deleteAdminAccessKeyRecord: vi.fn(),
  getAllGroups: vi.fn(),
  stepUp: vi.fn((fn: () => unknown) => fn()),
}))

vi.mock('@/api', () => ({
  adminAPI: {
    settings: {
      listAdminAccessKeys: mocks.listAdminAccessKeys,
      createAdminAccessKey: mocks.createAdminAccessKey,
      updateAdminAccessKey: mocks.updateAdminAccessKey,
      rotateAdminAccessKey: mocks.rotateAdminAccessKey,
      revokeAdminAccessKey: mocks.revokeAdminAccessKey,
      deleteAdminAccessKeyRecord: mocks.deleteAdminAccessKeyRecord,
    },
    groups: {
      getAll: mocks.getAllGroups,
    },
  },
}))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({ default: { template: '<div />' } }))
vi.mock('@/composables/useStepUp', () => ({
  useStepUp: () => ({ run: mocks.stepUp }),
  isStepUpCancelled: () => false,
}))

function mountSettings(props: Record<string, unknown> = {}) {
  return mount(AdminAccessKeysSettings, {
    props,
    global: {
      plugins: [
        createI18n({
          legacy: false,
          locale: 'zh',
          messages: {
            zh: { adminAccessKeys: zh.adminAccessKeys },
            en: { adminAccessKeys: en.adminAccessKeys },
          },
        }),
      ],
      stubs: { teleport: true },
    },
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  mocks.getAllGroups.mockResolvedValue([{ id: 7, name: '测试分组' }])
  mocks.listAdminAccessKeys.mockResolvedValue({
    items: [],
    permissions: [
      { id: 'accounts.read', label: '查看账户（脱敏）', scope: 'account', category: '账户' },
      { id: 'finance.read', label: '读取财务报表、明细、结算、对账与汇率', scope: 'global', category: '财务' },
    ],
  })
})

describe('管理员受限密钥配置', () => {
  it('中英文文案键保持一致，模型限制提示采用上游白名单语义', () => {
    expect(Object.keys(en.adminAccessKeys).sort()).toEqual(
      Object.keys(zh.adminAccessKeys).sort(),
    )
    expect(en.adminAccessKeys.modelAllowlistHint).toContain('restricts')
    expect(zh.adminAccessKeys.modelAllowlistHint).toContain('白名单')
  })

  it('加载失败时不允许创建密钥', async () => {
    mocks.listAdminAccessKeys.mockRejectedValueOnce(new Error('加载失败'))
    const wrapper = mountSettings()
    await flushPromises()
    expect(wrapper.get('[data-test="create"]').attributes('disabled')).toBeDefined()
    expect(wrapper.get('[role="alert"]').text()).toBe('加载失败')
  })

  it('分组模型权限独立勾选并保留所选分组，不隐式授予账户或全站权限', async () => {
    mocks.listAdminAccessKeys.mockResolvedValueOnce({
      items: [],
      permissions: [
        { id: 'accounts.models.write', label: '账户模型', scope: 'account', category: '账户' },
        { id: 'groups.models.read', label: '读取分组模型', scope: 'group', category: '分组模型' },
        { id: 'groups.models.write', label: '编辑分组模型', scope: 'group', category: '分组模型' },
      ],
    })
    mocks.createAdminAccessKey.mockResolvedValue({ key: 'once-secret', item: { id: '1' } })
    const wrapper = mountSettings()
    await flushPromises()
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('分组模型工具')
    await wrapper.get('[data-test="groups-0"]').setValue(['7'])
    expect(wrapper.text()).toContain('分组模型白名单会限制分组可调用的模型')
    await wrapper.get('input[value="groups.models.read"]').setValue(true)
    await wrapper.get('input[value="groups.models.write"]').setValue(true)
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    const input = mocks.createAdminAccessKey.mock.calls[0]![0]
    expect(input.policy.rules[0].permissions).toEqual(['groups.models.read', 'groups.models.write'])
    expect(input.policy.rules[0].group_ids).toEqual([7])
    expect(input.policy.rules[0].account_types).toEqual([])
    expect(input.policy.global_permissions).toEqual([])
  })

  it('分组选择不会隐式授予操作或全局权限，并支持多个规则，明文仅展示一次', async () => {
    mocks.createAdminAccessKey.mockResolvedValue({ key: 'once-secret', item: { id: '1' } })
    const wrapper = mountSettings()
    await flushPromises()
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('自动化')
    await wrapper.get('[data-test="groups-0"]').setValue(['7'])
    await wrapper.get('[data-test="add-rule"]').trigger('click')
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    const input = mocks.createAdminAccessKey.mock.calls[0]![0]
    expect(input.policy.global_permissions).toEqual([])
    expect(input.policy.rules).toHaveLength(2)
    expect(input.policy.rules[0].permissions).toEqual([])
    expect(input.policy.rules[0].account_types).toEqual([])
    expect(input.policy.rules[0].group_ids).toEqual([7])
    expect(mocks.stepUp).toHaveBeenCalledOnce()
    expect(wrapper.text()).toContain('once-secret')
    await wrapper.get('[data-test="dismiss-secret"]').trigger('click')
    expect(wrapper.text()).not.toContain('once-secret')
  })

  it('保存失败时保留表单并展示错误，不显示成功密钥', async () => {
    mocks.createAdminAccessKey.mockRejectedValue(new Error('服务不可用'))
    const wrapper = mountSettings()
    await flushPromises()
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('自动化')
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('服务不可用')
    expect(wrapper.find('[data-test="save"]').exists()).toBe(true)
    expect(wrapper.find('[data-test="dismiss-secret"]').exists()).toBe(false)
  })

  it('停用失败保持原状态，成功后更新状态；轮换及撤销均等待服务器确认', async () => {
    const item = {
      id: 'key-1',
      name: '自动化',
      description: '',
      enabled: true,
      key_prefix: 'adm_sc_1',
      expires_at: null,
      allowed_ips: [],
      policy: { rules: [], global_permissions: [] },
      revoked_at: null,
    }
    mocks.listAdminAccessKeys.mockResolvedValueOnce({ items: [item], permissions: [] })
    mocks.updateAdminAccessKey.mockRejectedValueOnce(new Error('更新失败'))
    const wrapper = mountSettings()
    await flushPromises()
    expect(wrapper.findAll('button').some(button => button.text() === '删除记录')).toBe(false)
    const click = async (text: string) => {
      await wrapper.findAll('button').find(button => button.text() === text)!.trigger('click')
      await flushPromises()
    }
    await click('停用')
    expect(wrapper.text()).toContain('已启用')
    expect(wrapper.text()).toContain('更新失败')
    mocks.updateAdminAccessKey.mockResolvedValueOnce({ ...item, enabled: false })
    await click('停用')
    expect(wrapper.text()).toContain('已停用')
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    mocks.rotateAdminAccessKey.mockResolvedValueOnce({
      item: { ...item, enabled: false },
      key: 'rotated-once',
    })
    await click('轮换')
    expect(mocks.rotateAdminAccessKey).toHaveBeenCalledWith('key-1')
    expect(wrapper.text()).toContain('rotated-once')
    mocks.revokeAdminAccessKey.mockRejectedValueOnce(new Error('撤销失败'))
    await click('永久撤销')
    expect(wrapper.text()).toContain('自动化')
    expect(wrapper.text()).toContain('撤销失败')
    mocks.revokeAdminAccessKey.mockResolvedValueOnce({ message: 'ok' })
    await click('永久撤销')
    expect(wrapper.text()).toContain('adm_sc_1')
    expect(wrapper.text()).toContain('已撤销')
    expect(wrapper.findAll('button').some(button => button.text() === '删除记录')).toBe(true)
    expect(mocks.stepUp).toHaveBeenCalledTimes(5)
    vi.restoreAllMocks()
  })

  it('删除已撤销记录时提示历史保留，取消和失败不移除，服务器确认后才移除', async () => {
    const item = {
      id: 'revoked-key',
      name: '已撤销自动化',
      enabled: false,
      key_prefix: 'revoked-prefix',
      policy: { rules: [], global_permissions: [] },
      revoked_at: '2026-10-22T00:00:00Z',
    }
    mocks.listAdminAccessKeys.mockResolvedValueOnce({ items: [item], permissions: [] })
    const wrapper = mountSettings()
    await flushPromises()
    const remove = () => wrapper.findAll('button').find(button => button.text() === '删除记录')!
    expect(remove()).toBeDefined()
    expect(wrapper.findAll('button').some(button => button.text() === '永久撤销')).toBe(false)
    const confirmSpy = vi.spyOn(window, 'confirm').mockReturnValue(false)
    try {
      await remove().trigger('click')
      expect(confirmSpy).toHaveBeenCalledWith(
        expect.stringContaining('删除只是从列表移除，历史操作记录仍会继续保留'),
      )
      expect(mocks.deleteAdminAccessKeyRecord).not.toHaveBeenCalled()
      expect(wrapper.text()).toContain('revoked-prefix')

      confirmSpy.mockReturnValue(true)
      mocks.deleteAdminAccessKeyRecord.mockRejectedValueOnce(new Error('删除失败'))
      await remove().trigger('click')
      await flushPromises()
      expect(wrapper.text()).toContain('删除失败')
      expect(wrapper.text()).toContain('revoked-prefix')

      let resolveDelete!: (value: { message: string }) => void
      mocks.deleteAdminAccessKeyRecord.mockReturnValueOnce(
        new Promise(r => {
          resolveDelete = r
        }),
      )
      await remove().trigger('click')
      expect(remove().attributes('disabled')).toBeDefined()
      expect(wrapper.text()).toContain('revoked-prefix')
      resolveDelete({ message: 'ok' })
      await flushPromises()
      expect(mocks.deleteAdminAccessKeyRecord).toHaveBeenLastCalledWith(item.id)
      expect(mocks.stepUp).toHaveBeenCalledTimes(2)
      expect(wrapper.text()).not.toContain('revoked-prefix')
      expect(wrapper.text()).toContain('历史操作记录仍会继续保留')
    } finally {
      confirmSpy.mockRestore()
      wrapper.unmount()
    }
  })

  it('编辑仅修改名称时保留所有规则且不会自动授予操作或全站权限', async () => {
    const rules = [
      {
        permissions: ['accounts.read'],
        group_ids: [7],
        all_groups: false,
        include_ungrouped: false,
        account_types: ['oauth'],
        platforms: ['openai'],
      },
      {
        permissions: [],
        group_ids: [8],
        all_groups: false,
        include_ungrouped: true,
        account_types: [],
        platforms: [],
      },
    ]
    const item = {
      id: 'key-2',
      name: '原名称',
      description: '',
      enabled: true,
      key_prefix: 'prefix',
      expires_at: null,
      allowed_ips: null,
      policy: { rules, global_permissions: null },
      revoked_at: null,
    }
    mocks.listAdminAccessKeys.mockResolvedValueOnce({ items: [item], permissions: [] })
    mocks.updateAdminAccessKey.mockResolvedValueOnce(item)
    const wrapper = mountSettings()
    await flushPromises()
    expect(wrapper.text()).toContain('测试分组')
    expect(wrapper.text()).toContain('全站权限：0 项')
    expect(wrapper.text()).toContain('按操作和资源范围授权；未勾选操作不生效')
    await wrapper.findAll('button').find(button => button.text() === '编辑权限')!.trigger('click')
    await wrapper.get('[data-test="name"]').setValue('新名称')
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    expect(mocks.updateAdminAccessKey).toHaveBeenCalledWith(
      'key-2',
      expect.objectContaining({
        name: '新名称',
        allowed_ips: [],
        policy: { rules, global_permissions: [], full_access: false },
      }),
    )
  })

  it('空数组返回 null 时仍可创建默认无权限密钥', async () => {
    mocks.listAdminAccessKeys.mockResolvedValueOnce({ items: null, permissions: null })
    mocks.createAdminAccessKey.mockResolvedValueOnce({
      key: 'new-secret',
      item: { id: 'key-3', policy: { rules: null, global_permissions: null } },
    })
    const wrapper = mountSettings()
    await flushPromises()
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('无权限')
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    expect(mocks.createAdminAccessKey.mock.calls[0]![0].policy.global_permissions).toEqual([])
    expect(wrapper.text()).toContain('new-secret')
  })

  it.each(['2025-01-02T03:04:56.123456Z', '2099-01-02T03:04:56.123456Z'])(
    '只改名称时精确保留到期时间 %s',
    async expiresAt => {
      const item = {
        id: 'expiry-key',
        name: '原名称',
        description: '',
        enabled: true,
        key_prefix: 'prefix',
        expires_at: expiresAt,
        allowed_ips: [],
        policy: { rules: [], global_permissions: [] },
        revoked_at: null,
      }
      mocks.listAdminAccessKeys.mockResolvedValueOnce({ items: [item], permissions: [] })
      mocks.updateAdminAccessKey.mockResolvedValueOnce(item)
      const wrapper = mountSettings()
      await flushPromises()
      await wrapper.findAll('button').find(button => button.text() === '编辑权限')!.trigger('click')
      await wrapper.get('[data-test="name"]').setValue('新名称')
      await wrapper.get('[data-test="save"]').trigger('click')
      await flushPromises()
      expect(mocks.updateAdminAccessKey).toHaveBeenCalledWith(
        'expiry-key',
        expect.objectContaining({ name: '新名称', expires_at: expiresAt }),
      )
      wrapper.unmount()
    },
  )

  it('允许主动修改和清空有效期，重试保持修改值，新建不会继承原有效期', async () => {
    const item = {
      id: 'expiry-edit',
      name: '原名称',
      description: '',
      enabled: true,
      key_prefix: 'prefix',
      expires_at: '2025-01-02T03:04:56.123456Z',
      allowed_ips: [],
      policy: { rules: [], global_permissions: [] },
      revoked_at: null,
    }
    mocks.listAdminAccessKeys.mockResolvedValueOnce({ items: [item], permissions: [] })
    const wrapper = mountSettings()
    await flushPromises()
    const edit = async () => {
      await wrapper.findAll('button').find(button => button.text() === '编辑权限')!.trigger('click')
    }
    const save = async () => {
      await wrapper.get('[data-test="save"]').trigger('click')
      await flushPromises()
    }
    await edit()
    const local = '2099-02-03T04:05'
    await wrapper.get('input[type="datetime-local"]').setValue(local)
    mocks.updateAdminAccessKey.mockRejectedValueOnce(new Error('重试'))
    await save()
    const expected = new Date(local).toISOString()
    expect(mocks.updateAdminAccessKey).toHaveBeenLastCalledWith(
      item.id,
      expect.objectContaining({ expires_at: expected }),
    )
    mocks.updateAdminAccessKey.mockResolvedValueOnce({ ...item, expires_at: expected })
    await save()
    expect(mocks.updateAdminAccessKey).toHaveBeenLastCalledWith(
      item.id,
      expect.objectContaining({ expires_at: expected }),
    )
    await edit()
    await wrapper.get('input[type="datetime-local"]').setValue('')
    mocks.updateAdminAccessKey.mockResolvedValueOnce({ ...item, expires_at: null })
    await save()
    expect(mocks.updateAdminAccessKey).toHaveBeenLastCalledWith(
      item.id,
      expect.objectContaining({ expires_at: null }),
    )
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('新建')
    await wrapper.get('input[type="datetime-local"]').setValue(local)
    mocks.createAdminAccessKey.mockResolvedValueOnce({
      key: 'new-secret',
      item: { ...item, id: 'new', expires_at: expected },
    })
    await save()
    expect(mocks.createAdminAccessKey).toHaveBeenLastCalledWith(
      expect.objectContaining({ expires_at: expected }),
    )
    wrapper.unmount()
  })
})

describe('全权兼容模式与旧版密钥提示', () => {
  it('检测到旧版密钥时展示使用提示，并可通过「生成全权兼容密钥」进入显式确认流程', async () => {
    mocks.createAdminAccessKey.mockResolvedValue({ key: 'compat-once', item: { id: 'compat-1' } })
    const wrapper = mountSettings({
      legacyKeyExists: true,
      legacyKeyEnabled: true,
      legacyKeyLastUsedAt: '2026-12-07T10:30:00Z',
    })
    await flushPromises()
    const banner = wrapper.get('[data-test="legacy-key-banner"]')
    expect(banner.text()).toContain('2026-12-07T10:30:00Z')
    await wrapper.get('[data-test="create-full-access"]').trigger('click')
    expect(wrapper.find('[data-test="full-access-phrase"]').exists()).toBe(true)
    expect(wrapper.get('[data-test="full-access-confirm"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="full-access-phrase"]').setValue('开启全权访问')
    await wrapper.get('[data-test="full-access-confirm"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('全权兼容迁移')
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    expect(mocks.createAdminAccessKey).toHaveBeenCalledWith(
      expect.objectContaining({
        name: '全权兼容迁移',
        confirm_full_access: true,
        policy: expect.objectContaining({ full_access: true }),
      }),
    )
  })

  it('默认关闭，取消不会授权，输入确认文字后才允许保存全权', async () => {
    mocks.createAdminAccessKey.mockResolvedValue({ key: 'once', item: { id: '1' } })
    const wrapper = mountSettings()
    await flushPromises()
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('兼容工具')
    const toggle = wrapper.get<HTMLInputElement>('[data-test="full-access"]')
    expect(toggle.element.checked).toBe(false)
    await toggle.setValue(true)
    expect(wrapper.get('[data-test="full-access-confirm"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="full-access-cancel"]').trigger('click')
    expect(toggle.element.checked).toBe(false)
    await toggle.setValue(true)
    await wrapper.get('[data-test="full-access-phrase"]').setValue('开启全权访问')
    await wrapper.get('[data-test="full-access-confirm"]').trigger('click')
    expect(wrapper.text()).toContain('资源规则已暂停')
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    expect(mocks.createAdminAccessKey.mock.calls[0]![0]).toMatchObject({
      policy: { full_access: true },
      confirm_full_access: true,
    })
  })

  it('关闭后保留原规则，并清除确认状态', async () => {
    const item = {
      id: 'key-1',
      name: '兼容',
      enabled: true,
      allowed_ips: [],
      policy: {
        full_access: true,
        rules: [
          {
            permissions: ['accounts.read'],
            group_ids: [7],
            account_types: ['oauth'],
            platforms: ['openai'],
          },
        ],
        global_permissions: [],
      },
    }
    mocks.listAdminAccessKeys.mockResolvedValueOnce({ items: [item], permissions: [] })
    mocks.updateAdminAccessKey.mockResolvedValueOnce(item)
    const wrapper = mountSettings()
    await flushPromises()
    expect(wrapper.text()).toContain('全权访问')
    await wrapper.findAll('button').find(b => b.text() === '编辑权限')!.trigger('click')
    const toggle = wrapper.get<HTMLInputElement>('[data-test="full-access"]')
    expect(toggle.element.checked).toBe(true)
    await toggle.setValue(false)
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    const input = mocks.updateAdminAccessKey.mock.calls[0]![1]
    expect(input.policy.full_access).toBe(false)
    expect(input.policy.rules[0].permissions).toEqual(['accounts.read'])
    expect(input.confirm_full_access).not.toBe(true)
  })
})

describe('全权确认失败与重复开启', () => {
  it('取消确认仍可保存受限配置，不能借确认弹窗直接保存', async () => {
    mocks.createAdminAccessKey.mockResolvedValue({ key: 'once', item: { id: '1' } })
    const wrapper = mountSettings()
    await flushPromises()
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="name"]').setValue('受限工具')
    await wrapper.get('[data-test="full-access"]').setValue(true)
    expect(wrapper.get('[data-test="save"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test="save"]').trigger('click')
    expect(mocks.createAdminAccessKey).not.toHaveBeenCalled()
    await wrapper.get('[data-test="full-access-cancel"]').trigger('click')
    await wrapper.get('[data-test="save"]').trigger('click')
    await flushPromises()
    expect(mocks.createAdminAccessKey.mock.calls[0]![0].policy.full_access).not.toBe(true)
    expect(mocks.createAdminAccessKey.mock.calls[0]![0].confirm_full_access).toBe(false)
  })

  it('关闭后再次开启需要重新输入确认文字', async () => {
    const wrapper = mountSettings()
    await flushPromises()
    await wrapper.get('[data-test="create"]').trigger('click')
    await wrapper.get('[data-test="full-access"]').setValue(true)
    await wrapper.get('[data-test="full-access-phrase"]').setValue('开启全权访问')
    await wrapper.get('[data-test="full-access-confirm"]').trigger('click')
    expect(wrapper.get('input[value="accounts.read"]').element.closest('fieldset[disabled]')).not.toBeNull()
    await wrapper.get('[data-test="full-access"]').setValue(false)
    await wrapper.get('[data-test="full-access"]').setValue(true)
    expect(wrapper.get<HTMLInputElement>('[data-test="full-access-phrase"]').element.value).toBe('')
    expect(wrapper.get('[data-test="full-access-confirm"]').attributes('disabled')).toBeDefined()
  })
})
