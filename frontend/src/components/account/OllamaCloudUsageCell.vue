<template>
  <div class="space-y-1 text-xs text-gray-600 dark:text-gray-400">
    <div v-if="loading && !usage" class="h-3 w-24 animate-pulse rounded bg-gray-200 dark:bg-gray-700" />
    <span v-else-if="error && !usage" class="text-red-600 dark:text-red-400">{{ error }}</span>
    <template v-else-if="officialWindows.length">
      <div class="font-medium">{{ t('admin.accounts.ollamaCloud.official') }}</div>
      <dl class="space-y-1">
        <div v-for="window in officialWindows" :key="window.label" class="flex flex-wrap items-baseline gap-x-2">
          <dt>{{ window.label }}</dt>
          <dd class="font-medium tabular-nums">{{ formatPercent(window.progress.utilization) }}</dd>
          <dd v-if="window.progress.resets_at" class="basis-full">
            {{ t('admin.accounts.ollamaCloud.resetsAt', { time: formatReset(window.progress.resets_at) }) }}
          </dd>
        </div>
      </dl>
    </template>
    <template v-else-if="localStats">
      <div>{{ t('admin.accounts.ollamaCloud.estimate') }} · {{ t('admin.accounts.ollamaCloud.fiveHour') }}</div>
      <div>{{ t('admin.accounts.ollamaCloud.localCounts', {
        requests: formatCount(localStats.requests), tokens: formatCount(localStats.tokens)
      }) }}</div>
    </template>
    <span v-else>—</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountUsageInfo } from '@/types'

const props = defineProps<{ usage?: AccountUsageInfo | null; loading?: boolean; error?: string | null }>()
const { locale, t } = useI18n()

const officialWindows = computed(() => {
  if (props.usage?.source !== 'official') return []
  const { five_hour, seven_day } = props.usage
  return [
    ...(five_hour ? [{ label: t('admin.accounts.ollamaCloud.fiveHour'), progress: five_hour }] : []),
    ...(seven_day ? [{ label: t('admin.accounts.ollamaCloud.sevenDay'), progress: seven_day }] : [])
  ]
})
const localStats = computed(() => props.usage?.source !== 'official' ? props.usage?.five_hour?.window_stats : undefined)
const formatPercent = (value: number) => new Intl.NumberFormat(locale.value, { style: 'percent', maximumFractionDigits: 2 }).format(value / 100)
const formatCount = (value: number) => new Intl.NumberFormat(locale.value).format(value)
const formatReset = (value: string) => new Date(value).toLocaleString(locale.value, { dateStyle: 'medium', timeStyle: 'short' })
</script>
