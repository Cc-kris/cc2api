<template>
  <div v-if="windows.length" class="mt-4 w-full border-t border-gray-100 pt-3 dark:border-dark-700/60">
    <p class="mb-2 text-xs font-medium text-gray-700 dark:text-gray-300">
      {{ t('channelStatus.quota.title') }}
    </p>
    <div
      v-for="window in windows"
      :key="window.id"
      class="flex flex-wrap items-center gap-x-3 gap-y-1 py-0.5"
    >
      <UsageProgressBar
        v-if="window.utilization !== null"
        :label="window.label"
        :utilization="window.utilization"
        :color="window.id === '5h' ? 'indigo' : 'purple'"
      />
      <span v-else class="text-xs text-gray-600 dark:text-gray-400">
        {{ window.label }} · {{ t('channelStatus.quota.usageUnavailable') }}
      </span>
      <time v-if="window.resetTime" :datetime="window.resetsAt ?? undefined" class="text-xs text-gray-600 dark:text-gray-400">
        {{ t('channelStatus.quota.resetsAt', { time: window.resetTime }) }}
      </time>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UserMonitorQuotaWindow } from '@/api/channelMonitor'
import UsageProgressBar from '@/components/account/UsageProgressBar.vue'
import { FeatureFlags, isFeatureFlagEnabled } from '@/utils/featureFlags'
import { formatDateTimeToMinute } from '@/utils/format'

const props = defineProps<{ summary?: UserMonitorQuotaWindow[] }>()
const { t, locale } = useI18n()
const windowOrder = ['5h', '7d'] as const

const windows = computed(() => {
  if (!isFeatureFlagEnabled(FeatureFlags.channelMonitorQuota) || !Array.isArray(props.summary)) return []

  return windowOrder.flatMap((id) => {
    const window = props.summary?.find((entry) => entry?.window === id)
    if (!window) return []
    const { utilization, resets_at: resetsAt } = window
    return [{
      id,
      label: t(`channelStatus.quota.windows.${id}`),
      utilization: typeof utilization === 'number' && Number.isFinite(utilization) && utilization >= 0 && utilization <= 100
        ? utilization
        : null,
      resetsAt,
      resetTime: typeof resetsAt === 'string' ? formatDateTimeToMinute(resetsAt, locale.value) : '',
    }]
  })
})
</script>
