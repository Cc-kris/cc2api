<template>
  <div v-if="schedule?.periods.length" class="mt-2 space-y-1 text-xs text-gray-500 dark:text-gray-400" data-testid="time-pricing-details">
    <div class="font-medium">{{ t('modelSquare.timePricing') }} · {{ schedule.timezone }}</div>
    <div v-for="(period, index) in periods" :key="index" :title="hint">
      <span v-if="schedule.weekdays_only">{{ t('modelSquare.timePricingWeekdays') }} </span>
      {{ formatMinute(period.start_minute) }}–{{ formatMinute(period.end_minute) }} · {{ period.multiplier }}×
    </div>
    <p>{{ hint }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TimePricingConfig } from '@/api/admin/channels'
import { formatMinute } from '@/utils/pricing'

const props = defineProps<{ schedule?: TimePricingConfig | null }>()
const { t } = useI18n()
const periods = computed(() => [...(props.schedule?.periods ?? [])].sort((a, b) => a.start_minute - b.start_minute))
const hint = computed(() => [
  t('modelSquare.timePricingRowHint'),
  ...(props.schedule?.weekdays_only ? [t('modelSquare.timePricingRowHintWeekdays')] : []),
  t('modelSquare.timePricingRowHintPeak'),
].join(' '))
</script>
