<template>
  <BaseDialog
    :show="show"
    :title="title"
    width="wide"
    @close="$emit('close')"
  >
    <div v-if="loading" class="py-8 text-center text-sm text-gray-500">
      {{ t('common.loading') }}
    </div>
    <div v-else-if="!detail" class="py-8 text-center text-sm text-gray-500">
      {{ t('channelStatus.detailLoadError') }}
    </div>
    <template v-else>
      <div class="w-full min-w-0 max-w-full overflow-x-auto">
        <table class="w-full text-left text-sm">
          <thead class="border-b border-gray-200 dark:border-dark-700">
            <tr class="text-xs uppercase tracking-wider text-gray-500 dark:text-gray-400">
              <th class="py-2 pr-3">{{ t('channelStatus.detailColumns.model') }}</th>
              <th class="py-2 pr-3">{{ t('channelStatus.detailColumns.latestStatus') }}</th>
              <th class="py-2 pr-3">{{ t('channelStatus.detailColumns.latestLatency') }}</th>
              <th class="py-2 pr-3">{{ t('channelStatus.detailColumns.availability7d') }}</th>
              <th class="py-2 pr-3">{{ t('channelStatus.detailColumns.availability15d') }}</th>
              <th class="py-2 pr-3">{{ t('channelStatus.detailColumns.availability30d') }}</th>
              <th class="py-2 pr-3">{{ t('channelStatus.detailColumns.avgLatency7d') }}</th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="m in detail.models"
              :key="m.model"
              class="border-b border-gray-100 dark:border-dark-800"
            >
              <td class="py-2 pr-3 font-medium text-gray-900 dark:text-gray-100">{{ modelLabel(m.model) }}</td>
              <td class="py-2 pr-3">
                <span
                  class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px]"
                  :class="statusBadgeClass(m.latest_status)"
                >
                  {{ statusLabel(m.latest_status) }}
                </span>
              </td>
              <td class="py-2 pr-3 text-gray-700 dark:text-gray-300">{{ formatLatency(m.latest_latency_ms) }}</td>
              <td
                v-for="win in modelWindows(m)"
                :key="win.days"
                class="py-2 pr-3 text-gray-700 dark:text-gray-300"
                :title="win.sampleHint ?? undefined"
              >
                <div class="flex flex-col items-start">
                  <span :data-testid="`model-${m.model}-window-${win.days}`">{{ win.text }}</span>
                  <span
                    v-if="win.sampleHint"
                    class="text-[11px] text-gray-500 dark:text-gray-400"
                    :data-testid="`model-${m.model}-window-${win.days}-hint`"
                  >{{ win.sampleHint }}</span>
                </div>
              </td>
              <td class="py-2 pr-3 text-gray-700 dark:text-gray-300">{{ formatLatency(m.avg_latency_7d_ms) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <MonitorQuotaSummary :summary="detail.quota_summary" />
    </template>

    <template #footer>
      <div class="flex justify-end">
        <button @click="$emit('close')" class="btn btn-secondary">
          {{ t('channelStatus.closeDetail') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import {
  status as fetchChannelMonitorDetail,
  type UserMonitorDetail,
  type UserMonitorModelDetail,
} from '@/api/channelMonitor'
import BaseDialog from '@/components/common/BaseDialog.vue'
import MonitorQuotaSummary from './monitor/MonitorQuotaSummary.vue'
import { useChannelMonitorFormat } from '@/composables/useChannelMonitorFormat'

const props = defineProps<{
  show: boolean
  monitorId: number | null
  title: string
}>()

defineEmits<{
  (e: 'close'): void
}>()

const { t } = useI18n()
const appStore = useAppStore()
const { modelLabel, statusLabel, statusBadgeClass, formatLatency, resolveHealthWindow } = useChannelMonitorFormat()

function modelWindows(m: UserMonitorModelDetail) {
  return [
    { days: 7, ...resolveHealthWindow(m.health_windows, 7, m.availability_7d) },
    { days: 15, ...resolveHealthWindow(m.health_windows, 15, m.availability_15d) },
    { days: 30, ...resolveHealthWindow(m.health_windows, 30, m.availability_30d) },
  ]
}

const detail = ref<UserMonitorDetail | null>(null)
const loading = ref(false)

watch(
  [() => props.show, () => props.monitorId],
  async ([show, id], _previous, onCleanup) => {
    detail.value = null
    loading.value = show && id != null
    if (!show || id == null) return

    let stale = false
    onCleanup(() => { stale = true })
    try {
      const result = await fetchChannelMonitorDetail(id)
      if (!stale) detail.value = result
    } catch (err: unknown) {
      if (!stale) appStore.showError(extractApiErrorMessage(err, t('channelStatus.detailLoadError')))
    } finally {
      if (!stale) loading.value = false
    }
  },
  { immediate: true },
)
</script>
