<template>
  <div class="flex items-center gap-2">
    <span class="text-sm text-gray-900 dark:text-gray-100">{{ modelLabel(row.primary_model) }}</span>
    <span
      v-if="row.mode === 'quota'"
      class="inline-flex items-center rounded-full bg-slate-100 px-2 py-0.5 text-[11px] font-medium text-slate-600 dark:bg-dark-700 dark:text-slate-300"
    >
      {{ quotaStateLabel(row.quota_snapshot?.state) }}
    </span>
    <HelpTooltip>
      <template #trigger>
        <span
          class="inline-flex items-center rounded-full px-2 py-0.5 text-[11px] font-medium"
          :class="statusBadgeClass(row.primary_status)"
        >
          {{ statusLabel(row.primary_status) }}
        </span>
      </template>
      <div class="space-y-2">
        <div class="text-xs font-semibold text-gray-100">
          {{ modelLabel(row.primary_model) }}
          <span
            class="ml-1 inline-flex items-center rounded-full px-1.5 py-0.5 text-[10px] font-medium"
            :class="statusBadgeClass(row.primary_status)"
          >
            {{ statusLabel(row.primary_status) }}
          </span>
        </div>
        <div v-if="primaryHealth7d.fromHealthWindow" class="text-[11px] text-gray-300" data-testid="primary-health-7d">
          <span>{{ t('admin.channelMonitor.columns.availability7d') }}: {{ primaryHealth7d.text }}</span>
          <span v-if="primaryHealth7d.sampleHint" class="ml-1 text-gray-400">({{ primaryHealth7d.sampleHint }})</span>
        </div>
        <div v-if="(row.extra_models?.length ?? 0) === 0 && (row.extra_models_status?.length ?? 0) === 0" class="text-[11px] text-gray-300">
          {{ t('monitorCommon.extraModelsEmpty') }}
        </div>
        <div v-else class="space-y-1">
          <div class="text-[11px] font-semibold uppercase tracking-wide text-gray-400">
            {{ t('monitorCommon.extraModelsHeader') }}
          </div>
          <table class="w-full text-left text-[11px]">
            <thead>
              <tr class="text-gray-400">
                <th class="py-0.5 pr-2 font-medium">{{ t('admin.channelMonitor.columns.primaryModel') }}</th>
                <th class="py-0.5 pr-2 font-medium">{{ t('admin.channelMonitor.columns.actions') }}</th>
                <th v-if="showExtraHealthColumn" class="py-0.5 pr-2 font-medium">{{ t('admin.channelMonitor.columns.availability7d') }}</th>
                <th class="py-0.5 font-medium">{{ t('admin.channelMonitor.columns.latency') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in (row.extra_models_status || [])" :key="m.model">
                <td class="py-0.5 pr-2 text-gray-100">{{ m.model }}</td>
                <td class="py-0.5 pr-2">
                  <span
                    class="inline-flex items-center rounded-full px-1.5 py-0.5 text-[10px]"
                    :class="statusBadgeClass(m.status)"
                  >
                    {{ statusLabel(m.status) }}
                  </span>
                </td>
                <td
                  v-if="showExtraHealthColumn"
                  class="py-0.5 pr-2 text-gray-100"
                  :title="extraHealth7d(m).sampleHint ?? undefined"
                  :data-testid="`extra-health-7d-${m.model}`"
                >
                  <div>{{ extraHealth7d(m).text }}</div>
                  <div v-if="extraHealth7d(m).sampleHint" class="text-[10px] text-gray-400">
                    {{ extraHealth7d(m).sampleHint }}
                  </div>
                </td>
                <td class="py-0.5 text-gray-100">{{ formatLatency(m.latency_ms) }}</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </HelpTooltip>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ChannelMonitor, ExtraModelStatus } from '@/api/admin/channelMonitor'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import { useChannelMonitorFormat } from '@/composables/useChannelMonitorFormat'

const props = defineProps<{
  row: ChannelMonitor
}>()

const { t } = useI18n()
const { modelLabel, statusLabel, statusBadgeClass, formatLatency, resolveHealthWindow } = useChannelMonitorFormat()

const primaryHealth7d = computed(() => resolveHealthWindow(props.row.health_windows, 7, props.row.availability_7d))
const showExtraHealthColumn = computed(() =>
  (props.row.extra_models_status || []).some((m) => Array.isArray(m.health_windows) && m.health_windows.length > 0),
)
const extraHealth7d = (m: ExtraModelStatus) => resolveHealthWindow(m.health_windows, 7, null)

function quotaStateLabel(state?: string | null): string {
  const key = `monitorCommon.quotaState.${state || 'unknown'}`
  const translated = t(key)
  return translated === key ? t('monitorCommon.quotaState.unknown') : translated
}
</script>
