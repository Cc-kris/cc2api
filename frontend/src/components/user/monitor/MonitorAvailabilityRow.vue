<template>
  <div class="mt-3 flex items-end justify-between">
    <div class="text-[11px] uppercase tracking-widest text-gray-400">
      {{ windowLabel }}
    </div>
    <div class="flex items-baseline gap-0.5" :title="sampleHint ?? undefined">
      <span
        class="text-3xl font-bold tabular-nums leading-none"
        :style="colorStyle"
        data-testid="availability-row-value"
      >
        {{ displayValue }}
      </span>
      <span
        v-if="hasNumericValue"
        class="text-base font-semibold leading-none"
        :style="colorStyle"
      >%</span>
    </div>
  </div>
  <div
    v-if="sampleHint || samplesLabel"
    class="mt-1 flex flex-wrap items-center justify-end gap-x-2 gap-y-0.5 text-[11px] text-gray-400 text-right"
  >
    <span v-if="sampleHint" data-testid="availability-row-sample-hint">{{ sampleHint }}</span>
    <span v-if="samplesLabel">{{ samplesLabel }}</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { HEALTH_WINDOW_EMPTY, hslForPct } from '@/composables/useChannelMonitorFormat'

const props = defineProps<{
  windowLabel: string
  value: number | null
  samplesLabel?: string
  unknown?: boolean
  sampleHint?: string | null
}>()

const { t } = useI18n()

const hasNumericValue = computed(() =>
  !props.unknown && props.value !== null && typeof props.value === 'number' && !Number.isNaN(props.value),
)

const displayValue = computed(() => {
  if (props.unknown) return HEALTH_WINDOW_EMPTY
  if (!hasNumericValue.value) return t('monitorCommon.latencyEmpty')
  return (props.value as number).toFixed(2)
})

const colorStyle = computed(() => {
  const colour = hslForPct(hasNumericValue.value ? props.value : null)
  return colour ? { color: colour } : { color: 'rgb(156 163 175)' }
})
</script>
