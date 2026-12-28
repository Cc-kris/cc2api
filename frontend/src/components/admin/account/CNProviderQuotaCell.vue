<template>
  <div class="min-w-[220px] space-y-1 whitespace-nowrap" data-testid="cn-provider-quota-cell">
    <div class="flex min-w-0 items-center justify-between gap-2 text-xs">
      <span class="min-w-0 truncate">
        <span class="text-gray-500 dark:text-gray-400">{{ t('cnProviders.balance') }}</span>{{ ' ' }}<span
          class="font-medium text-gray-700 dark:text-gray-200"
          data-testid="quota-balance"
        >{{ balanceText }}</span>
      </span>
      <span v-if="currentSnapshot?.state === 'stale'" class="shrink-0 rounded bg-amber-100 px-1.5 py-0.5 text-amber-800 dark:bg-amber-900/30 dark:text-amber-200" data-testid="quota-stale">
        {{ message('stale', 'Stale', '已过期') }}
      </span>
      <button
        type="button"
        class="shrink-0 rounded px-1.5 py-0.5 text-indigo-600 hover:bg-indigo-50 disabled:cursor-wait disabled:opacity-50 dark:text-indigo-300 dark:hover:bg-dark-700"
        :disabled="refreshing"
        :aria-label="refreshing ? message('refreshing', 'Refreshing quota', '正在查询额度') : message('refresh', 'Refresh quota', '查询额度')"
        @click="refreshQuota"
      >
        {{ refreshing ? message('refreshing', 'Refreshing…', '查询中…') : message('refresh', 'Refresh', '查询') }}
      </button>
    </div>
    <div class="flex items-center justify-between gap-2 text-xs text-gray-500 dark:text-gray-400">
      <span>{{ message('limitLabel', 'Limit', '上限') }}</span>
      <span data-testid="quota-limit">{{ limitText }}</span>
    </div>
    <UsageProgressBar
      v-for="window in windows"
      :key="window.id"
      :data-testid="`quota-window-${window.id}`"
      :label="window.id === 'monthly' ? (platform === 'cline' ? '30d' : '1m') : t(window.id === '5h' ? 'channelStatus.quota.windows.5h' : 'channelStatus.quota.windows.week')"
      :utilization="window.utilization"
      :resets-at="window.resetsAt"
      :color="window.id === '5h' ? 'indigo' : window.id === 'weekly' ? 'purple' : 'emerald'"
      label-width="wide"
    >
      <template #reset="{ countdown }">
        <button
          v-if="window.resetsAt"
          type="button"
          class="shrink-0 whitespace-nowrap rounded px-1 text-[10px] text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700"
          :aria-label="t('channelStatus.quota.resetsAt', { time: formatDateTimeToMinute(window.resetsAt, locale) })"
          :aria-pressed="showAbsoluteReset[window.id]"
          @click="showAbsoluteReset[window.id] = !showAbsoluteReset[window.id]"
        >
          <time :datetime="window.resetsAt">{{ showAbsoluteReset[window.id] ? formatDateTimeToMinute(window.resetsAt, locale) : countdown }}</time>
        </button>
      </template>
    </UsageProgressBar>
    <div v-if="progress && !windows.length" class="min-w-0">
      <UsageProgressBar
        :label="message('balanceLabel', 'Remaining', '剩余')"
        :utilization="progress.remainingPercent"
        :resets-at="progress.resetsAt"
        color="emerald"
        remaining-capacity
        :meter-label="message('balanceLabel', 'Remaining', '剩余')"
      />
    </div>
    <p v-if="requestError" role="status" class="whitespace-normal text-xs text-gray-500 dark:text-gray-400" data-testid="quota-refresh-status">
      {{ message('refreshFailed', 'Quota refresh failed', '查询失败') }}
    </p>
    <p v-else-if="!progress && !windows.length" class="text-xs text-gray-400" data-testid="quota-unavailable">
      {{ statusText }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { CNProviderQuotaSnapshot } from '@/types'
import { formatDateTimeToMinute } from '@/utils/format'
import UsageProgressBar from '@/components/account/UsageProgressBar.vue'

const props = defineProps<{
  accountId: number
  platform?: string
  snapshot?: CNProviderQuotaSnapshot | null
}>()

const { t, te, locale } = useI18n()
const message = (key: string, fallbackEn: string, fallbackZh: string = fallbackEn) => {
  const path = `admin.accounts.cnQuota.${key}`
  const translated = typeof te === 'function' && te(path) ? t(path) : ''
  return translated || (locale.value.startsWith('zh') ? fallbackZh : fallbackEn)
}
const refreshing = ref(false)
const currentSnapshot = ref<CNProviderQuotaSnapshot | null>(props.snapshot ?? null)
watch(() => props.snapshot, (snapshot) => { currentSnapshot.value = snapshot ?? null })
const requestError = ref(false)
let controller: AbortController | null = null
let requestSequence = 0

onBeforeUnmount(() => {
  requestSequence++
  controller?.abort()
  controller = null
})

const validAmount = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value) && value >= 0
const formatAmount = (value: number | null | undefined) =>
  validAmount(value) ? new Intl.NumberFormat(locale.value, { maximumFractionDigits: 4 }).format(value) : '--'
const balanceText = computed(() => {
  const snapshot = currentSnapshot.value
  if (!snapshot || !['fresh', 'stale'].includes(snapshot.state) || !validAmount(snapshot.remaining)) return '--'
  const formatted = formatAmount(snapshot.remaining)
  return snapshot.unit ? `${formatted} ${snapshot.unit}` : formatted
})
const limitText = computed(() => {
  const snapshot = currentSnapshot.value
  if (!snapshot || !['fresh', 'stale'].includes(snapshot.state) || !validAmount(snapshot.limit)) return '--'
  const formatted = formatAmount(snapshot.limit)
  return snapshot.unit ? `${formatted} ${snapshot.unit}` : formatted
})
const progress = computed(() => {
  const snapshot = currentSnapshot.value
  if (snapshot && ['fresh', 'stale'].includes(snapshot.state) && validAmount(snapshot.remaining) && validAmount(snapshot.limit) && snapshot.limit > 0) {
    return {
      remainingPercent: Math.min(100, Math.max(0, snapshot.remaining / snapshot.limit * 100)),
      resetsAt: snapshot.reset_at,
    }
  }
  return null
})
const showAbsoluteReset = ref({ '5h': false, weekly: false, monthly: false })
const windows = computed(() => {
  const snapshot = currentSnapshot.value
  if (!snapshot || !['fresh', 'stale'].includes(snapshot.state)) return []
  return (['5h', 'weekly', 'monthly'] as const).flatMap((id) => {
    const tier = snapshot.tiers?.find((item) => item.window === id)
    if (!tier || !validAmount(tier.used_percent)) return []
    const resetsAt = tier.reset_at && Number.isFinite(Date.parse(tier.reset_at)) ? tier.reset_at : null
    return [{ id, utilization: tier.used_percent, resetsAt }]
  })
})

const statusText = computed(() => {
  if (refreshing.value) return message('refreshing', 'Refreshing quota', '查询中')
  if (requestError.value || currentSnapshot.value?.state === 'failed') return message('refreshFailed', 'Quota refresh failed', '查询失败')
  if (currentSnapshot.value?.state === 'stale') return message('stale', 'Showing saved quota snapshot', '显示旧额度快照')
  return message('unavailable', 'Quota unavailable', '暂无额度数据')
})

const refreshQuota = async () => {
  if (refreshing.value) return
  controller?.abort()
  const currentController = new AbortController()
  controller = currentController
  const sequence = ++requestSequence
  refreshing.value = true
  requestError.value = false
  try {
    const data = await adminAPI.accounts.getUsage(props.accountId, {
      source: 'active',
      force: true,
      signal: currentController.signal,
    })
    if (sequence === requestSequence && !currentController.signal.aborted) {
      const snapshot = data.cn_provider_quota_snapshot
      if (snapshot?.state === 'fresh' || snapshot?.state === 'stale') {
        currentSnapshot.value = snapshot
      } else {
        requestError.value = true
      }
    }
  } catch {
    if (sequence === requestSequence && !currentController.signal.aborted) requestError.value = true
  } finally {
    if (sequence === requestSequence) {
      refreshing.value = false
      controller = null
    }
  }
}
</script>
