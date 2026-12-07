import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { defineComponent } from 'vue'
import OpsErrorDetailsModal from '../OpsErrorDetailsModal.vue'
import { opsAPI } from '@/api/admin/ops'

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

vi.mock('@/api/admin/ops', () => {
  const opsAPI = {
    listRequestErrors: vi.fn(),
    listUpstreamErrors: vi.fn(),
  }

  return {
    opsAPI,
    default: opsAPI,
  }
})

const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: { show: { type: Boolean, default: false } },
  template: '<div v-if="show"><slot /></div>',
})

const SelectStub = defineComponent({
  name: 'SelectStub',
  props: {
    modelValue: { type: [String, Number, Boolean, null], default: null },
    options: { type: Array, default: () => [] },
  },
  emits: ['update:modelValue'],
  template: '<select />',
})

const OpsErrorLogTableStub = defineComponent({
  name: 'OpsErrorLogTable',
  props: {
    rows: { type: Array, default: () => [] },
    total: { type: Number, default: 0 },
    loading: { type: Boolean, default: false },
    page: { type: Number, default: 1 },
    pageSize: { type: Number, default: 10 },
  },
  template: '<div class="ops-error-log-table-stub" />',
})

describe('OpsErrorDetailsModal', () => {
  it('SLA 明细使用自定义时间窗口并携带 SLA 过滤条件', async () => {
    vi.mocked(opsAPI.listRequestErrors).mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 10,
      pages: 1,
    } as any)

    const wrapper = mount(OpsErrorDetailsModal, {
      props: {
        show: false,
        timeRange: 'custom',
        customStartTime: '2026-05-28T00:00:00.000Z',
        customEndTime: '2026-05-28T01:00:00.000Z',
        platform: 'openai',
        groupId: 12,
        errorType: 'request',
        preset: {
          title: 'SLA 明细',
          impactPlatformSla: true,
          view: 'all',
        },
      },
      global: {
        stubs: {
          BaseDialog: BaseDialogStub,
          Select: SelectStub,
          OpsErrorLogTable: OpsErrorLogTableStub,
        },
      },
    })

    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(opsAPI.listRequestErrors).toHaveBeenCalledWith(expect.objectContaining({
      start_time: '2026-05-28T00:00:00.000Z',
      end_time: '2026-05-28T01:00:00.000Z',
      impact_platform_sla: '1',
      view: 'all',
      platform: 'openai',
      group_id: 12,
    }))
    expect(vi.mocked(opsAPI.listRequestErrors).mock.calls[0][0]).not.toHaveProperty('time_range', 'custom')
  })

  it('上游错误明细默认不按 upstream 阶段过滤', async () => {
    vi.mocked(opsAPI.listUpstreamErrors).mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 10,
      pages: 1,
    } as any)

    const wrapper = mount(OpsErrorDetailsModal, {
      props: {
        show: false,
        timeRange: '1h',
        platform: '',
        groupId: null,
        errorType: 'upstream',
        preset: {
          title: '上游错误',
          category: 'upstream_error',
          view: 'all',
        },
      },
      global: {
        stubs: {
          BaseDialog: BaseDialogStub,
          Select: SelectStub,
          OpsErrorLogTable: OpsErrorLogTableStub,
        },
      },
    })

    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(opsAPI.listUpstreamErrors).toHaveBeenCalledWith(expect.objectContaining({
      time_range: '1h',
      category: 'upstream_error',
      view: 'all',
    }))
    const params = vi.mocked(opsAPI.listUpstreamErrors).mock.calls[0][0]
    expect(params).not.toHaveProperty('phase', 'upstream')
    expect(params).not.toHaveProperty('client_failed', '1')

    const phaseSelect = wrapper.findAllComponents(SelectStub).find((select) =>
      (select.props('options') as Array<{ value: string; label: string }>).some((option) =>
        option.value === 'account_auth' && option.label === 'admin.ops.errorDetails.phase.accountAuth',
      ),
    )
    expect(phaseSelect).toBeDefined()
    phaseSelect!.vm.$emit('update:modelValue', 'account_auth')
    await flushPromises()
    expect(opsAPI.listUpstreamErrors).toHaveBeenLastCalledWith(expect.objectContaining({ phase: 'account_auth' }))

    await wrapper.setProps({ show: false, resumeState: true })
    await wrapper.setProps({ show: true, resumeState: true })
    await flushPromises()
    expect(opsAPI.listUpstreamErrors).toHaveBeenLastCalledWith(expect.objectContaining({ phase: 'account_auth' }))
    wrapper.unmount()
  })
})
