<template>
  <!-- 分时高峰倍率（V09-R07 / AC17）：时段 + 倍率，按服务器本地时间。
       计费判定完全以服务端 PeakMultiplierAt 为准，这里只做提示。 -->
  <span
    v-if="window"
    :class="[
      'inline-flex items-center whitespace-nowrap rounded-full px-2.5 py-1 text-[11px] font-semibold',
      active
        ? 'bg-rose-50 text-rose-700 dark:bg-rose-900/30 dark:text-rose-300'
        : 'bg-gray-100 text-gray-600 dark:bg-dark-600 dark:text-gray-300',
    ]"
    :title="t('groups.peakRateTimezone')"
  >
    {{ label }}
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatPeakMultiplier, isWithinPeakWindow, peakRateWindow, type PeakRateFields } from '@/utils/peak-rate'

const props = withDefaults(defineProps<{ peakRate?: PeakRateFields | null }>(), { peakRate: null })

const { t } = useI18n()

const window = computed(() => peakRateWindow(props.peakRate))
const active = computed(() => isWithinPeakWindow(window.value))
const label = computed(() => {
  const w = window.value
  if (!w) return ''
  return t(active.value ? 'groups.peakRateActive' : 'groups.peakRate', {
    multiplier: formatPeakMultiplier(w.multiplier),
    start: w.start,
    end: w.end,
  })
})
</script>