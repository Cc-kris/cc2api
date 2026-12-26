import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import BulkEditAccountModal from '../BulkEditAccountModal.vue'
import ModelWhitelistSelector from '../ModelWhitelistSelector.vue'
import { adminAPI } from '@/api/admin'

const { showError, showSuccess } = vi.hoisted(() => ({ showError: vi.fn(), showSuccess: vi.fn() }))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
    showInfo: vi.fn()
  })
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      bulkUpdate: vi.fn(),
      checkMixedChannelRisk: vi.fn()
    }
  }
}))

vi.mock('@/api/admin/accounts', () => ({
  getAntigravityDefaultModelMapping: vi.fn()
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) =>
        params ? `${key}:${JSON.stringify(params)}` : key
    })
  }
})

function mountModal(extraProps: Record<string, unknown> = {}) {
  return mount(BulkEditAccountModal, {
    props: {
      show: true,
      accountIds: [1, 2],
      selectedPlatforms: ['antigravity'],
      selectedTypes: ['apikey'],
      proxies: [],
      groups: [],
      ...extraProps
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        ConfirmDialog: {
          props: ['show', 'message'],
          emits: ['confirm', 'cancel'],
          template: '<div v-if="show"><span>{{ message }}</span><button data-testid="confirm-dialog-confirm" @click="$emit(\'confirm\')">confirm</button></div>'
        },
        Select: {
          props: ['modelValue', 'options'],
          emits: ['update:modelValue'],
          template: `
            <select
              v-bind="$attrs"
              :value="modelValue"
              @change="$emit('update:modelValue', $event.target.value)"
            >
              <option v-for="option in options" :key="option.value" :value="option.value">
                {{ option.label }}
              </option>
            </select>
          `
        },
        ProxySelector: true,
        GroupSelector: true,
        Icon: true
      }
    }
  })
}

describe('BulkEditAccountModal', () => {
  beforeEach(() => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockReset()
    vi.mocked(adminAPI.accounts.checkMixedChannelRisk).mockReset()
    showError.mockReset()
    showSuccess.mockReset()

    vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValue({
      success: 2,
      unchanged: 0,
      failed: 0,
      success_ids: [1, 2],
      failed_ids: [],
      results: []
    })
    vi.mocked(adminAPI.accounts.checkMixedChannelRisk).mockResolvedValue({
      has_risk: false
    } as any)
  })

  it('单独确认并提交上游倍率及统一变更原因', async () => {
    const wrapper = mountModal({
      selectedAccounts: [
        { id: 1, upstream_cost_multiplier: '1.0000' },
        { id: 2, upstream_cost_multiplier: '1.2000' }
      ]
    })

    await wrapper.get('#bulk-edit-upstream-multiplier-enabled').setValue(true)
    await wrapper.get('#bulk-edit-upstream-multiplier').setValue('1.3500')
    await wrapper.get('[data-testid="bulk-upstream-multiplier-reason"]').setValue('上游供应商统一调价')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')

    expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    expect(wrapper.find('[data-testid="confirm-dialog-confirm"]').exists()).toBe(true)

    await wrapper.get('[data-testid="confirm-dialog-confirm"]').trigger('click')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      upstream_cost_multiplier: '1.3500',
      upstream_cost_multiplier_change_reason: '上游供应商统一调价'
    })
  })

  it('antigravity 白名单包含 Gemini 图片模型且过滤掉普通 GPT 模型', async () => {
    const wrapper = mountModal()
    const selector = wrapper.findComponent(ModelWhitelistSelector)
    expect(selector.exists()).toBe(true)

    const toggle = selector.get('button[aria-expanded="false"][aria-controls]')
    const listId = toggle.attributes('aria-controls')
    const list = selector.get<HTMLDivElement>(`[id="${listId}"]`)
    expect(list.element.style.display).toBe('none')
    await toggle.trigger('click')
    expect(toggle.attributes('aria-expanded')).toBe('true')
    expect(list.element.style.display).not.toBe('none')

    expect(list.text()).toContain('gemini-3.1-flash-image')
    expect(list.text()).toContain('gemini-2.5-flash-image')
    expect(list.text()).not.toContain('gpt-5.3-codex')
  })

  it('antigravity 映射预设包含图片映射并过滤 OpenAI 预设', async () => {
    const wrapper = mountModal()

    const mappingTab = wrapper.findAll('button').find((btn) => btn.text().includes('admin.accounts.modelMapping'))
    expect(mappingTab).toBeTruthy()
    await mappingTab!.trigger('click')

    expect(wrapper.text()).toContain('3.1-Flash-Image透传')
    expect(wrapper.text()).toContain('3-Pro-Image→3.1')
    expect(wrapper.text()).not.toContain('GPT-5.3 Codex Spark')
  })

  it('仅勾选模型限制且白名单留空时，应提交空 model_mapping 以支持所有模型', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['anthropic'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      credentials: {
        model_mapping: {}
      }
    })
  })

  it('OpenAI 账号批量编辑可开启自动透传', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_passthrough: true
      }
    })
  })

  it('OpenAI OAuth 批量编辑应提交 OAuth 专属 WS mode 字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-ws-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-ws-mode-select"]').setValue('passthrough')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_oauth_responses_websockets_v2_mode: 'passthrough',
        openai_oauth_responses_websockets_v2_enabled: true
      }
    })
  })

  it('OpenAI API Key 批量编辑不显示 WS mode 入口', () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    expect(wrapper.find('#bulk-edit-openai-ws-mode-enabled').exists()).toBe(false)
  })

  it('OpenAI OAuth 批量编辑应提交 codex_cli_only 字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-codex-cli-only-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-codex-cli-only-toggle').trigger('click')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        codex_cli_only: true
      }
    })
  })

  it('OpenAI OAuth 批量编辑应提交 codex_fingerprint_mode 字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-codex-identity-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-codex-identity-mode-select"]').setValue('session')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { codex_fingerprint_mode: 'session' }
    })
  })

  it('OpenAI API Key 批量编辑应提交 structured_output_mode 字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-structured-output-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-structured-output-mode-select"]').setValue('force_non_strict')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: { structured_output_mode: 'force_non_strict' }
    })
  })

  it('OpenAI API Key 批量编辑应提交 API Key 专属 WS mode 字段', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-apikey-ws-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-apikey-ws-mode-select"]').setValue('ctx_pool')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_apikey_responses_websockets_v2_mode: 'ctx_pool',
        openai_apikey_responses_websockets_v2_enabled: true
      }
    })
  })

  it('筛选 OpenAI 账号批量编辑应提交 Compact 模式和专属模型映射', async () => {
    const wrapper = mountModal({
      accountIds: [],
      selectedPlatforms: [],
      selectedTypes: [],
      target: {
        mode: 'filtered',
        filters: { platform: 'openai' },
        previewCount: 12,
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth', 'apikey']
      }
    })

    await wrapper.get('#bulk-edit-openai-compact-mode-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-compact-mode-select"]').setValue('force_on')
    await wrapper.get('#bulk-edit-openai-compact-model-mapping-enabled').setValue(true)
    await wrapper.get('[data-testid="bulk-edit-openai-compact-model-mapping-add"]').trigger('click')
    const inputs = wrapper.findAll('[data-testid="bulk-edit-openai-compact-model-mapping-input"]')
    await inputs[0].setValue('gpt-5.4')
    await inputs[1].setValue('gpt-5.4-openai-compact')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: { platform: 'openai' },
      extra: {
        openai_compact_mode: 'force_on'
      },
      credentials: {
        compact_model_mapping: {
          'gpt-5.4': 'gpt-5.4-openai-compact'
        }
      }
    })
  })

  it('OpenAI 账号批量编辑可关闭自动透传', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_passthrough: false,
        openai_oauth_passthrough: false
      }
    })
  })

  it('开启 OpenAI 自动透传时不再同时提交模型限制', async () => {
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['oauth']
    })

    await wrapper.get('#bulk-edit-openai-passthrough-enabled').setValue(true)
    await wrapper.get('#bulk-edit-openai-passthrough-toggle').trigger('click')
    await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
      extra: {
        openai_passthrough: true
      }
    })
    expect(wrapper.text()).toContain('admin.accounts.openai.modelRestrictionDisabledByPassthrough')
  })

  it('filtered-results 模式下应提交 filters 而不是 account_ids', async () => {
    const wrapper = mountModal({
      accountIds: [],
      target: {
        mode: 'filtered',
        filters: {
          platform: 'openai',
          type: 'oauth',
          status: 'active',
          group: '12',
          search: 'bulk-target',
          privacy_mode: 'training_set_cf_blocked'
        },
        previewCount: 5,
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth']
      }
    })

    await wrapper.get('#bulk-edit-status-enabled').setValue(true)
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledTimes(1)
    expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
      filters: {
        platform: 'openai',
        type: 'oauth',
        status: 'active',
        group: '12',
        search: 'bulk-target',
        privacy_mode: 'training_set_cf_blocked'
      },
      status: 'active'
    })
  })

  it('真实 API 返回 422 时保留已填写字段', async () => {
    vi.mocked(adminAPI.accounts.bulkUpdate).mockRejectedValueOnce({ status: 422, message: '字段不适用' })
    const wrapper = mountModal({
      selectedPlatforms: ['openai'],
      selectedTypes: ['apikey']
    })

    await wrapper.get('#bulk-edit-base-url-enabled').setValue(true)
    const baseURLInput = wrapper.get('#bulk-edit-base-url')
    await baseURLInput.setValue('https://retry.example.invalid')
    await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
    await flushPromises()

    expect((baseURLInput.element as HTMLInputElement).value).toBe('https://retry.example.invalid')
    expect(wrapper.find('#bulk-edit-account-form').exists()).toBe(true)
  })

  describe('批量请求头覆写', () => {
    const field = '#bulk-edit-header-override-enabled'
    const toggle = '#bulk-edit-header-override-toggle'
    const body = '#bulk-edit-header-override-body'
    const nameInput = 'input[placeholder="admin.accounts.headerOverride.namePlaceholder"]'
    const valueInput = 'input[placeholder="admin.accounts.headerOverride.valuePlaceholder"]'
    type Wrapper = ReturnType<typeof mountModal>

    async function enable(wrapper: Wrapper) {
      await wrapper.get(field).setValue(true)
      await wrapper.get(toggle).trigger('click')
    }

    async function addRow(wrapper: Wrapper, name: string, value = 'test') {
      const editor = wrapper.get(body)
      await editor.findAll('button').find(btn => btn.text().includes('headerOverride.addRow'))!.trigger('click')
      const inputs = editor.findAll(nameInput)
      await inputs[inputs.length - 1].setValue(name)
      await editor.findAll(valueInput)[inputs.length - 1].setValue(value)
    }

    async function submit(wrapper: Wrapper) {
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()
    }

    it.each([
      { selectedPlatforms: ['anthropic'], marker: 'anthropic-version' },
      { selectedPlatforms: ['openai'], marker: 'originator' },
      { selectedPlatforms: ['openai', 'anthropic'], marker: 'anthropic-version' }
    ])('允许 $selectedPlatforms 的 API Key 并按目标填入模板', async ({ selectedPlatforms, marker }) => {
      const wrapper = mountModal({ selectedPlatforms })
      await enable(wrapper)
      expect(wrapper.get(body).text()).toContain('admin.accounts.headerOverride.info')
      await wrapper.get(body).findAll('button').find(btn => btn.text().includes('headerOverride.fillTemplate'))!.trigger('click')
      const names = wrapper.findAll<HTMLInputElement>(nameInput).map(input => input.element.value)
      expect(names).toContain(marker)
    })

    it.each([
      { selectedPlatforms: ['openai', 'gemini'], selectedTypes: ['apikey'] },
      { selectedPlatforms: ['anthropic'], selectedTypes: ['apikey', 'oauth'] },
      { selectedPlatforms: ['openai'], selectedTypes: ['oauth'] },
      { selectedPlatforms: ['kimi'], selectedTypes: ['apikey'] },
      { selectedPlatforms: ['grok'], selectedTypes: ['apikey'] },
      { selectedPlatforms: [], selectedTypes: ['apikey'] },
      { selectedPlatforms: ['openai'], selectedTypes: [] }
    ])('不支持的目标 $selectedPlatforms / $selectedTypes 隐藏整块', props => {
      expect(mountModal(props).find(field).exists()).toBe(false)
    })

    it('按筛选目标开启并提交规范化覆写对象，与现有 credentials 合并', async () => {
      const filters = { platform: 'openai', type: 'apikey' }
      const wrapper = mountModal({
        accountIds: [],
        target: { mode: 'filtered', filters, previewCount: 2, selectedPlatforms: ['openai'], selectedTypes: ['apikey'] }
      })
      await enable(wrapper)
      await addRow(wrapper, ' X-Test ', ' custom ')
      await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
      await submit(wrapper)
      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
        filters,
        credentials: { model_mapping: {}, header_override_enabled: true, header_overrides: { 'x-test': 'custom' } }
      })
    })

    it.each([0, 1])('开启且仅有 %i 个空行时显式提交空对象', async count => {
      const wrapper = mountModal({ selectedPlatforms: ['anthropic'] })
      await enable(wrapper)
      if (count) await addRow(wrapper, ' ', ' ')
      await submit(wrapper)
      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
        credentials: { header_override_enabled: true, header_overrides: {} }
      })
    })

    it('明确关闭时提示清除且忽略未完成行，提交 false 和空对象', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'] })
      await enable(wrapper)
      await addRow(wrapper, 'bad name')
      await wrapper.get(toggle).trigger('click')
      expect(wrapper.get(body).text()).toContain('admin.accounts.headerOverride.bulkDisableHint')
      expect(wrapper.find(nameInput).exists()).toBe(false)
      await submit(wrapper)
      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
        credentials: { header_override_enabled: false, header_overrides: {} }
      })
    })

    it.each(['未触碰', '取消勾选', '重开弹窗', '切换为不适用目标'])('%s 不写入覆写键', async scenario => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'] })
      if (scenario !== '未触碰') {
        await enable(wrapper)
        await addRow(wrapper, 'X-Test')
        if (scenario === '取消勾选') await wrapper.get(field).setValue(false)
        if (scenario === '重开弹窗') {
          await wrapper.setProps({ show: false })
          await wrapper.setProps({ show: true })
          expect(wrapper.find(body).exists()).toBe(false)
        }
        if (scenario === '切换为不适用目标') await wrapper.setProps({ selectedTypes: ['oauth'] })
      }
      await wrapper.get('#bulk-edit-model-restriction-enabled').setValue(true)
      await submit(wrapper)
      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], { credentials: { model_mapping: {} } })
    })

    it.each([
      { names: ['Authorization'], error: 'blockedName' },
      { names: ['X-Test', ' x-test '], error: 'duplicateName' },
      { names: ['bad name'], error: 'invalidName' }
    ])('拒绝 $error 并中止整个提交', async ({ names, error }) => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'] })
      await enable(wrapper)
      for (const name of names) await addRow(wrapper, name)
      await wrapper.get('#bulk-edit-status-enabled').setValue(true)
      await submit(wrapper)
      expect(showError).toHaveBeenCalledWith(`admin.accounts.headerOverride.${error}`)
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })

    it('不能与上游倍率同时提交', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'] })
      await wrapper.get(field).setValue(true)
      await wrapper.get('#bulk-edit-upstream-multiplier-enabled').setValue(true)
      await submit(wrapper)
      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkEdit.upstreamSeparateOnly')
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })
  })

  describe('上游请求 ID 头', () => {
    it('未勾选时输入框禁用，请求体不带该字段', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
      const input = wrapper.get('#bulk-edit-upstream-request-id-header')
      expect((input.element as HTMLInputElement).disabled).toBe(true)

      await wrapper.get('#bulk-edit-status-enabled').setValue(true)
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], { status: 'active' })
    })

    it('勾选并填写后写入 extra.upstream_request_id_header（去掉首尾空白）', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
      await wrapper.get('#bulk-edit-upstream-request-id-header-enabled').setValue(true)
      const input = wrapper.get('#bulk-edit-upstream-request-id-header')
      expect((input.element as HTMLInputElement).disabled).toBe(false)
      await input.setValue('  X-Oneapi-Request-Id ')
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).not.toHaveBeenCalled()
      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
        extra: { upstream_request_id_header: 'X-Oneapi-Request-Id' }
      })
    })

    it('和其他 extra 字段一起提交时合并到同一个 extra', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['oauth'] })
      await wrapper.get('#bulk-edit-openai-codex-cli-only-enabled').setValue(true)
      await wrapper.get('#bulk-edit-upstream-request-id-header-enabled').setValue(true)
      await wrapper.get('#bulk-edit-upstream-request-id-header').setValue('x-request-id')
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
        extra: { codex_cli_only: false, upstream_request_id_header: 'x-request-id' }
      })
    })

    it('头名不合法时提示错误且不提交', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
      await wrapper.get('#bulk-edit-upstream-request-id-header-enabled').setValue(true)
      await wrapper.get('#bulk-edit-upstream-request-id-header').setValue('bad header:')
      expect(wrapper.find('[data-testid="upstream-request-id-header-error"]').exists()).toBe(true)

      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith('admin.accounts.upstreamRequestIdHeaderInvalid')
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })

    it('勾选后留空时提示批量不能清空且不提交', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
      await wrapper.get('#bulk-edit-upstream-request-id-header-enabled').setValue(true)
      await wrapper.get('#bulk-edit-upstream-request-id-header').setValue('   ')
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkEdit.upstreamRequestIdHeaderRequired')
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })

    it('不能和上游倍率同时提交', async () => {
      const wrapper = mountModal({ selectedPlatforms: ['openai'], selectedTypes: ['apikey'] })
      await wrapper.get('#bulk-edit-upstream-multiplier-enabled').setValue(true)
      await wrapper.get('[data-testid="bulk-upstream-multiplier-reason"]').setValue('上游供应商统一调价')
      await wrapper.get('#bulk-edit-upstream-request-id-header-enabled').setValue(true)
      await wrapper.get('#bulk-edit-upstream-request-id-header').setValue('x-request-id')
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkEdit.upstreamSeparateOnly')
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })
  })

  describe('V09-AC189 OpenAI 端点能力与 Responses 模式', () => {
    it('OpenAI API Key 可同时提交端点能力与 Responses 模式', async () => {
      const wrapper = mountModal({
        selectedPlatforms: ['openai'],
        selectedTypes: ['apikey']
      })

      await wrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)
      await wrapper.get('[data-testid="bulk-edit-openai-responses-mode-select"]').setValue('force_responses')
      await wrapper.get('#bulk-edit-openai-capabilities-enabled').setValue(true)
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
        extra: { openai_responses_mode: 'force_responses' },
        credentials: { openai_capabilities: ['chat_completions', 'embeddings'] }
      })
    })

    it('OpenAI OAuth 与混合类型不显示 Responses 模式，但保留端点能力', () => {
      const oauthWrapper = mountModal({
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth']
      })
      expect(oauthWrapper.find('#bulk-edit-openai-responses-mode-enabled').exists()).toBe(false)
      expect(oauthWrapper.find('#bulk-edit-openai-capabilities-enabled').exists()).toBe(true)

      const mixedWrapper = mountModal({
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth', 'apikey']
      })
      expect(mixedWrapper.find('#bulk-edit-openai-responses-mode-enabled').exists()).toBe(false)
      expect(mixedWrapper.find('#bulk-edit-openai-long-context-enabled').exists()).toBe(false)
      expect(mixedWrapper.find('#bulk-edit-openai-capabilities-enabled').exists()).toBe(true)
    })

    it('移除 chat_completions 时回退强制 Responses 为 auto 并禁用选择，且至少保留一项能力', async () => {
      const wrapper = mountModal({
        selectedPlatforms: ['openai'],
        selectedTypes: ['apikey']
      })

      await wrapper.get('#bulk-edit-openai-responses-mode-enabled').setValue(true)
      const modeSelect = wrapper.get('[data-testid="bulk-edit-openai-responses-mode-select"]')
      await modeSelect.setValue('force_responses')

      await wrapper.get('#bulk-edit-openai-capabilities-enabled').setValue(true)
      const chatCheckbox = wrapper.get('[data-testid="bulk-edit-openai-capability-chat_completions"]')
      const embeddingsCheckbox = wrapper.get('[data-testid="bulk-edit-openai-capability-embeddings"]')

      await chatCheckbox.setValue(false)
      await flushPromises()

      expect((modeSelect.element as HTMLSelectElement).value).toBe('auto')
      expect((modeSelect.element as HTMLSelectElement).disabled).toBe(true)
      expect(wrapper.find('[data-testid="bulk-edit-openai-responses-disabled-hint"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="bulk-edit-openai-capabilities-clear-forced-hint"]').exists()).toBe(true)

      // 尝试取消最后一项能力 embeddings 应被阻止
      await embeddingsCheckbox.setValue(false)
      expect((embeddingsCheckbox.element as HTMLInputElement).checked).toBe(true)

      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([1, 2], {
        extra: { openai_responses_mode: 'auto' },
        credentials: { openai_capabilities: ['embeddings'] }
      })
    })
  })

  describe('V09-AC190 OpenAI 长上下文计费与影子账号继承', () => {
    it('OpenAI API Key 批次不显示长上下文计费开关', () => {
      const wrapper = mountModal({
        selectedPlatforms: ['openai'],
        selectedTypes: ['apikey']
      })
      expect(wrapper.find('#bulk-edit-openai-long-context-enabled').exists()).toBe(false)
    })

    it('仅选中孤立影子账号时给出警示并阻止提交', async () => {
      const wrapper = mountModal({
        accountIds: [11],
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth'],
        selectedAccounts: [
          { id: 11, platform: 'openai', type: 'oauth', parent_account_id: 10 }
        ]
      })

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-openai-long-context-toggle').trigger('click')

      expect(wrapper.find('[data-testid="bulk-edit-openai-long-context-shadow-warning"]').exists()).toBe(true)

      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith(
        expect.stringContaining('admin.accounts.bulkEdit.longContextShadowParentRequired')
      )
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })

    it('父账号与影子账号同选时提示继承并提交布尔值，且回显 shadow_inheritance_count', async () => {
      vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValueOnce({
        success: 2,
        unchanged: 0,
        failed: 0,
        shadow_inheritance_count: 3,
        success_ids: [10, 11],
        failed_ids: [],
        results: []
      })
      const wrapper = mountModal({
        accountIds: [10, 11],
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth'],
        selectedAccounts: [
          { id: 10, platform: 'openai', type: 'oauth', parent_account_id: null },
          { id: 11, platform: 'openai', type: 'oauth', parent_account_id: 10 }
        ]
      })

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-openai-long-context-toggle').trigger('click')

      expect(wrapper.find('[data-testid="bulk-edit-openai-long-context-shadow-hint"]').exists()).toBe(true)

      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([10, 11], {
        extra: { openai_long_context_billing_enabled: true }
      })
      expect(showSuccess).toHaveBeenCalledWith(
        expect.stringContaining('admin.accounts.bulkEdit.resultSummaryWithShadowInheritance')
      )
      expect(showSuccess).toHaveBeenCalledWith(expect.stringContaining('"shadowCount":3'))
    })

    it('部分失败时在结果面板内展示影子账号继承计数', async () => {
      vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValueOnce({
        success: 1,
        unchanged: 0,
        failed: 1,
        success_ids: [10],
        failed_ids: [12],
        shadow_inheritance_count: 2,
        results: [
          { account_id: 10, success: true, status: 'success' },
          { account_id: 12, success: false, status: 'failed' }
        ]
      })
      const wrapper = mountModal({
        accountIds: [10, 12],
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth'],
        selectedAccounts: [
          { id: 10, platform: 'openai', type: 'oauth', parent_account_id: null },
          { id: 12, platform: 'openai', type: 'oauth', parent_account_id: null }
        ]
      })

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(wrapper.get('[data-testid="bulk-edit-shadow-inheritance-summary"]').text()).toContain('"count":2')
    })

    it('后端返回 400 影子父账号错误时透传错误信息并保留弹窗', async () => {
      vi.mocked(adminAPI.accounts.bulkUpdate).mockRejectedValueOnce({
        status: 400,
        message: 'select the parent account when bulk-updating only shadow accounts'
      })
      const wrapper = mountModal({
        accountIds: [11],
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth']
      })

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-openai-long-context-toggle').trigger('click')
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith(
        'select the parent account when bulk-updating only shadow accounts'
      )
      expect(wrapper.find('#bulk-edit-account-form').exists()).toBe(true)
    })

    it('长上下文计费与上游倍率不能同时提交', async () => {
      const wrapper = mountModal({
        accountIds: [10],
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth'],
        selectedAccounts: [
          { id: 10, platform: 'openai', type: 'oauth', parent_account_id: null }
        ]
      })

      await wrapper.get('#bulk-edit-upstream-multiplier-enabled').setValue(true)
      await wrapper.get('[data-testid="bulk-upstream-multiplier-reason"]').setValue('上游供应商统一调价')
      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith('admin.accounts.bulkEdit.upstreamSeparateOnly')
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })

    it('筛选模式若包含孤立影子账号明细同样阻止提交', async () => {
      const wrapper = mountModal({
        accountIds: [],
        selectedPlatforms: [],
        selectedTypes: [],
        target: {
          mode: 'filtered',
          filters: { platform: 'openai', type: 'oauth' },
          previewCount: 1,
          selectedPlatforms: ['openai'],
          selectedTypes: ['oauth'],
          selectedAccounts: [
            { id: 21, platform: 'openai', type: 'oauth', parent_account_id: 20 }
          ]
        }
      })

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith(
        expect.stringContaining('admin.accounts.bulkEdit.longContextShadowParentRequired')
      )
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })

    it('跨页选中且父账号在选中 ID 集合内时不误拦截，交由后端校验', async () => {
      vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValueOnce({
        success: 2,
        unchanged: 0,
        failed: 0,
        shadow_inheritance_count: 1,
        success_ids: [10, 11],
        failed_ids: [],
        results: []
      })
      const wrapper = mountModal({
        accountIds: [10, 11],
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth'],
        selectedAccounts: [
          { id: 11, platform: 'openai', type: 'oauth', parent_account_id: 10 }
        ]
      })

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-openai-long-context-toggle').trigger('click')

      expect(wrapper.find('[data-testid="bulk-edit-openai-long-context-shadow-warning"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="bulk-edit-openai-long-context-unsupported-warning"]').exists()).toBe(false)

      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith([10, 11], {
        extra: { openai_long_context_billing_enabled: true }
      })
      expect(showError).not.toHaveBeenCalled()
    })

    it('跨页选中但父账号不在选中 ID 集合内时仍准确拦截', async () => {
      const wrapper = mountModal({
        accountIds: [11, 12],
        selectedPlatforms: ['openai'],
        selectedTypes: ['oauth'],
        selectedAccounts: [
          { id: 11, platform: 'openai', type: 'oauth', parent_account_id: 10 }
        ]
      })

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-openai-long-context-toggle').trigger('click')

      expect(wrapper.find('[data-testid="bulk-edit-openai-long-context-shadow-warning"]').exists()).toBe(true)

      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(showError).toHaveBeenCalledWith(
        expect.stringContaining('admin.accounts.bulkEdit.longContextShadowParentRequired')
      )
      expect(adminAPI.accounts.bulkUpdate).not.toHaveBeenCalled()
    })

    it('筛选模式超过预览上限时仍显示长上下文开关并可提交至后端', async () => {
      vi.mocked(adminAPI.accounts.bulkUpdate).mockResolvedValueOnce({
        success: 150,
        unchanged: 0,
        failed: 0,
        shadow_inheritance_count: 5,
        success_ids: [],
        failed_ids: [],
        results: []
      })
      const wrapper = mountModal({
        accountIds: [],
        selectedPlatforms: [],
        selectedTypes: [],
        target: {
          mode: 'filtered',
          filters: { platform: 'openai', type: 'oauth' },
          previewCount: 150,
          selectedPlatforms: ['openai'],
          selectedTypes: ['oauth'],
          selectedAccounts: undefined
        }
      })

      expect(wrapper.find('#bulk-edit-openai-long-context-enabled').exists()).toBe(true)
      expect(wrapper.find('[data-testid="bulk-edit-openai-long-context-shadow-warning"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="bulk-edit-openai-long-context-unsupported-warning"]').exists()).toBe(false)

      await wrapper.get('#bulk-edit-openai-long-context-enabled').setValue(true)
      await wrapper.get('#bulk-edit-openai-long-context-toggle').trigger('click')
      await wrapper.get('#bulk-edit-account-form').trigger('submit.prevent')
      await flushPromises()

      expect(adminAPI.accounts.bulkUpdate).toHaveBeenCalledWith({
        filters: { platform: 'openai', type: 'oauth' },
        extra: { openai_long_context_billing_enabled: true }
      })
      expect(showSuccess).toHaveBeenCalledWith(
        expect.stringContaining('admin.accounts.bulkEdit.resultSummaryWithShadowInheritance')
      )
    })
  })
})
