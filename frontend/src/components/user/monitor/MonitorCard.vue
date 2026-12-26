<template>
  <button
    type="button"
    class="group text-left p-5 rounded-2xl min-h-[280px] w-full min-w-0 bg-white/70 backdrop-blur-xl border border-gray-200/80 shadow-card dark:bg-dark-800/60 dark:border-dark-700/70 hover:-translate-y-1 hover:shadow-card-hover dark:hover:border-primary-500/30 hover:border-gray-300 transition-all duration-300 ease-out flex flex-col"
    @click="emit('click')"
  >
    <!-- Header: icon + name/model + status chip -->
    <div class="flex items-start gap-3">
      <span
        class="w-9 h-9 rounded-xl ring-1 ring-black/5 dark:ring-white/10 grid place-items-center flex-shrink-0"
        :class="[providerGradient(item.provider), providerTintClass]"
      >
        <ProviderIcon :provider="item.provider" :size="20" />
      </span>
      <div class="flex-1 min-w-0">
        <div class="text-base font-semibold truncate text-gray-900 dark:text-gray-100">
          {{ item.name }}
        </div>
        <div class="mt-0.5 flex items-center gap-1.5 min-w-0">
          <span
            class="inline-flex items-center rounded-md px-1.5 py-0.5 text-[10px] font-medium flex-shrink-0"
            :class="providerBadgeClass(item.provider)"
          >
            {{ providerLabel(item.provider) }}
          </span>
          <span class="font-mono text-xs truncate text-gray-500 dark:text-gray-400">
            {{ modelLabel(item.primary_model) }}
          </span>
          <span
            v-if="item.group_name"
            class="inline-flex items-center rounded-md px-1.5 py-0.5 text-[10px] font-medium bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-300 flex-shrink-0"
          >
            {{ item.group_name }}
          </span>
        </div>
      </div>
      <span
        class="px-2.5 py-1 rounded-full text-xs font-semibold flex-shrink-0"
        :class="statusBadgeClass(item.primary_status)"
      >
        {{ statusLabel(item.primary_status) }}
      </span>
    </div>

    <!-- Metrics -->
    <MonitorMetricPair
      primary-icon="bolt"
      :primary-label="t('monitorCommon.dialogLatency')"
      :primary-value="formatLatency(item.primary_latency_ms)"
      primary-unit="ms"
      secondary-icon="globe"
      :secondary-label="t('monitorCommon.endpointPing')"
      :secondary-value="formatLatency(item.primary_ping_latency_ms)"
      secondary-unit="ms"
    />

    <!-- Divider -->
    <div class="mt-4 border-t border-gray-100 dark:border-dark-700/60"></div>

    <!-- Availability row -->
    <MonitorAvailabilityRow
      :window-label="availabilityLabel"
      :value="effectiveAvailability.value"
      :unknown="effectiveAvailability.unknown"
      :sample-hint="effectiveAvailability.sampleHint"
      :samples-label="extraModelsCountLabel"
    />

    <div
      v-if="extraModelWindows.length > 0"
      class="mt-2 space-y-1 border-t border-gray-100 pt-2 dark:border-dark-700/60"
      data-testid="card-extra-models-health"
    >
      <div
        v-for="extra in extraModelWindows"
        :key="extra.model"
        class="flex items-center justify-between gap-2 text-[11px]"
      >
        <span class="truncate font-mono text-gray-500 dark:text-gray-400">{{ modelLabel(extra.model) }}</span>
        <span
          class="flex-shrink-0 text-right tabular-nums text-gray-700 dark:text-gray-300"
          :title="extra.resolution.sampleHint ?? undefined"
          :data-testid="`card-extra-health-${extra.model}`"
        >
          {{ extra.resolution.text }}
          <span v-if="extra.resolution.sampleHint" class="ml-1 text-gray-400">{{ extra.resolution.sampleHint }}</span>
        </span>
      </div>
    </div>

    <MonitorQuotaSummary :summary="item.quota_summary" />

    <!-- Timeline -->
    <div class="w-full min-w-0 overflow-x-auto">
      <MonitorTimeline
        class="min-w-[298px]"
        :buckets="item.timeline"
        :countdown-seconds="countdownSeconds"
      />
    </div>
  </button>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UserMonitorView } from '@/api/channelMonitor'
import {
  useChannelMonitorFormat,
  findHealthWindow,
  providerGradient,
} from '@/composables/useChannelMonitorFormat'
import ProviderIcon from './ProviderIcon.vue'
import MonitorMetricPair from './MonitorMetricPair.vue'
import MonitorAvailabilityRow from './MonitorAvailabilityRow.vue'
import MonitorTimeline from './MonitorTimeline.vue'
import MonitorQuotaSummary from './MonitorQuotaSummary.vue'

const PROVIDER_TINT: Record<string, string> = {
  openai: 'text-emerald-600 dark:text-emerald-300',
  anthropic: 'text-orange-600 dark:text-orange-300',
  gemini: 'text-sky-600 dark:text-sky-300',
}

const props = withDefaults(
  defineProps<{
    item: UserMonitorView
    window: '7d' | '15d' | '30d'
    availabilityValue: number | null
    availabilityUnknown?: boolean
    availabilitySampleHint?: string | null
    countdownSeconds: number
  }>(),
  {
    availabilityUnknown: undefined,
    availabilitySampleHint: undefined,
  },
)

const emit = defineEmits<{
  (e: 'click'): void
}>()

const { t } = useI18n()
const {
  modelLabel,
  statusLabel,
  statusBadgeClass,
  providerLabel,
  providerBadgeClass,
  formatLatency,
  resolveHealthWindow,
} = useChannelMonitorFormat()

const windowDays = computed(() => (props.window === '7d' ? 7 : props.window === '15d' ? 15 : 30))

const effectiveAvailability = computed(() => {
  if (props.availabilityUnknown !== undefined) {
    return {
      value: props.availabilityValue,
      unknown: props.availabilityUnknown,
      sampleHint: props.availabilitySampleHint ?? null,
    }
  }
  if (findHealthWindow(props.item.health_windows, windowDays.value)) {
    const resolved = resolveHealthWindow(props.item.health_windows, windowDays.value, props.availabilityValue)
    return {
      value: resolved.availabilityPct,
      unknown: !resolved.isKnown,
      sampleHint: resolved.sampleHint,
    }
  }
  return {
    value: props.availabilityValue,
    unknown: false,
    sampleHint: props.availabilitySampleHint ?? null,
  }
})

const extraModelWindows = computed(() => {
  const extras = props.item.extra_models ?? []
  if (!extras.some((m) => Array.isArray(m.health_windows) && m.health_windows.length > 0)) {
    return []
  }
  return extras.map((m) => ({
    model: m.model,
    resolution: resolveHealthWindow(m.health_windows, windowDays.value, null),
  }))
})

const providerTintClass = computed(() =>
  PROVIDER_TINT[props.item.provider] ?? 'text-gray-500 dark:text-gray-300'
)

const availabilityLabel = computed(() => {
  const win = t(`channelStatus.windowTab.${props.window}`)
  return `${t('monitorCommon.availabilityPrefix')} · ${win}`
})

const extraModelsCountLabel = computed(() => {
  const count = props.item.extra_models?.length ?? 0
  if (count === 0) return undefined
  return t('monitorCommon.extraModelsCount', { n: count })
})
</script>
