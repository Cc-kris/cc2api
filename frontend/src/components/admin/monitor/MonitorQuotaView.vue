<template>
  <section v-if="showQuota && windows.length" class="min-w-0 space-y-2" data-testid="monitor-quota">
    <h4 class="text-xs font-medium text-gray-700 dark:text-gray-300">{{ message('title', 'Quota usage') }}</h4>
    <div v-for="window in windows" :key="window.id" class="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
      <UsageProgressBar
        v-if="window.utilization !== null"
        :label="window.label"
        :utilization="window.utilization"
        :resets-at="window.resetsAt"
        :color="window.id === 'five_hour' || window.id === '5h' ? 'indigo' : 'purple'"
        label-width="auto"
      />
      <span v-else class="text-xs text-gray-600 dark:text-gray-400">
        {{ window.label }} · {{ message('usageUnavailable', 'Usage unavailable') }}
      </span>
      <time v-if="window.resetTime" :datetime="window.resetsAt ?? undefined" class="text-xs text-gray-600 dark:text-gray-400">
        {{ message('resetsAt', 'Resets {time}', { time: window.resetTime }) }}
      </time>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ChannelMonitor } from '@/api/admin/channelMonitor'
import UsageProgressBar from '@/components/account/UsageProgressBar.vue'
import { formatDateTimeToMinute } from '@/utils/format'

const props = defineProps<{
  monitor: Pick<ChannelMonitor, 'mode' | 'quota_snapshot'>
  showQuota: boolean
}>()
const { t, te, locale } = useI18n()
const message = (key: string, fallback: string, values?: Record<string, string>) => {
  const path = `channelStatus.quota.${key}`
  return te(path) ? t(path, values ?? {}) : fallback.replace('{time}', values?.time ?? '')
}

const shortWindows = new Map([
  ['five_hour', '5h'], ['seven_day', '7d'],
  ['5h', '5h'], ['7d', '7d'], ['week', 'week'],
])
const adminWindows = new Set([
  'seven_day_sonnet', 'seven_day_fable',
  'gemini_shared_daily', 'gemini_pro_daily', 'gemini_flash_daily',
  'gemini_shared_minute', 'gemini_pro_minute', 'gemini_flash_minute',
  'grok_weekly', 'grok_requests', 'grok_tokens',
])

function windowLabel(id: string): string | null {
  const short = shortWindows.get(id)
  if (short) return message(`windows.${short}`, short)
  if (adminWindows.has(id)) return t(`admin.channelMonitor.quotaWindows.${id}`)
  if (id.startsWith('antigravity:')) return id.slice('antigravity:'.length) || null
  return null
}

const windows = computed(() => {
  if (!props.showQuota) return []
  const raw = props.monitor.quota_snapshot?.quota_summary
  if (!Array.isArray(raw)) return []
  return raw.flatMap((item) => {
    if (!item || typeof item.window !== 'string') return []
    const label = windowLabel(item.window)
    if (!label) return []
    const resetAt = typeof item.resets_at === 'string' && Number.isFinite(Date.parse(item.resets_at)) ? item.resets_at : null
    // Account usage may exceed quota; only legacy public aliases are bounded to 100%.
    const isLegacyAlias = ['5h', '7d', 'week'].includes(item.window)
    const utilization = typeof item.utilization === 'number' && Number.isFinite(item.utilization) && item.utilization >= 0
      && (!isLegacyAlias || item.utilization <= 100)
      ? item.utilization
      : null
    return [{
      id: item.window,
      label,
      utilization,
      resetsAt: resetAt,
      resetTime: resetAt ? formatDateTimeToMinute(resetAt, locale.value) : '',
    }]
  })
})
</script>
