<template>
  <div>
    <!-- Window stats row (above progress bar) -->
    <div
      v-if="windowStats && (windowStats.requests > 0 || windowStats.tokens > 0 || estimatedWeeklyCost !== null)"
      class="mb-0.5 flex items-center"
    >
      <div class="flex items-center gap-1.5 text-[9px] text-gray-500 dark:text-gray-400">
        <span class="rounded bg-gray-100 px-1.5 py-0.5 dark:bg-gray-800">
          {{ formatRequests }} req
        </span>
        <span class="rounded bg-gray-100 px-1.5 py-0.5 dark:bg-gray-800">
          {{ formatTokens }}
        </span>
        <span class="rounded bg-gray-100 px-1.5 py-0.5 dark:bg-gray-800" :title="t('usage.accountBilled')">
          A ${{ formatAccountCost }}
        </span>
        <span
          v-if="windowStats?.user_cost != null"
          class="rounded bg-gray-100 px-1.5 py-0.5 dark:bg-gray-800"
          :title="t('usage.userBilled')"
        >
          U ${{ formatUserCost }}
        </span>
        <span
          v-if="estimatedWeeklyCost !== null"
          data-testid="estimated-weekly-cost"
          class="rounded bg-blue-50 px-1.5 py-0.5 text-blue-700 dark:bg-blue-900/30 dark:text-blue-300"
          :title="t('admin.accounts.usageWindow.weeklyEstimatedCostTooltip')"
        >
          {{ t('admin.accounts.usageWindow.weeklyEstimatedCostLabel') }} ${{ formatEstimatedWeeklyCost }}
        </span>
      </div>
    </div>

    <!-- Progress bar row -->
    <div class="flex items-center gap-1">
      <!-- Label badge (fixed width for alignment) -->
      <span
        :class="['shrink-0 rounded px-1 text-center text-[10px] font-medium', labelWidth === 'auto' ? 'whitespace-nowrap' : labelWidth === 'wide' ? 'w-14 whitespace-nowrap' : 'w-[32px]', labelClass]"
        :aria-hidden="remainingCapacity || undefined"
      >
        {{ label }}
      </span>

      <!-- Progress bar container -->
      <div
        class="h-1.5 w-8 shrink-0 overflow-hidden rounded-full bg-gray-200 dark:bg-gray-700"
        :role="remainingCapacity ? 'meter' : undefined"
        :aria-label="remainingCapacity ? (meterLabel || label) : undefined"
        :aria-valuemin="remainingCapacity ? 0 : undefined"
        :aria-valuemax="remainingCapacity ? 100 : undefined"
        :aria-valuenow="remainingCapacity ? boundedPercent : undefined"
        :aria-valuetext="remainingCapacity ? displayPercent : undefined"
      >
        <div
          :class="['h-full motion-safe:transition-[width] duration-300', barClass]"
          :style="{ width: barWidth }"
        ></div>
      </div>

      <!-- Percentage -->
      <span :class="['w-[32px] shrink-0 text-right text-[10px] font-medium', textClass]" :aria-hidden="remainingCapacity || undefined">
        {{ displayPercent }}
      </span>

      <!-- Reset time -->
      <slot v-if="shouldShowResetTime" name="reset" :countdown="formatResetTime">
        <span class="shrink-0 text-[10px] text-gray-400">{{ formatResetTime }}</span>
      </slot>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useIntervalFn } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import type { WindowStats } from '@/types'
import { formatCompactNumber } from '@/utils/format'

const props = defineProps<{
  label: string
  utilization: number // Percentage (0-100+)
  resetsAt?: string | null
  color: 'indigo' | 'emerald' | 'purple' | 'amber'
  windowStats?: WindowStats | null
  showNowWhenIdle?: boolean
  remainingCapacity?: boolean
  meterLabel?: string
  labelWidth?: 'wide' | 'auto'
  showEstimatedWeeklyCost?: boolean
}>()

const { t } = useI18n()

const MAX_TIMEOUT_MS = 2_147_483_647
let resetBoundaryTimer: ReturnType<typeof setTimeout> | null = null

const clearResetBoundaryTimer = () => {
  if (resetBoundaryTimer !== null) {
    clearTimeout(resetBoundaryTimer)
    resetBoundaryTimer = null
  }
}

const scheduleResetBoundaryTimer = () => {
  clearResetBoundaryTimer()
  if (!props.resetsAt || (typeof document !== 'undefined' && document.hidden)) return
  const targetMs = new Date(props.resetsAt).getTime()
  if (!Number.isFinite(targetMs)) return
  const delayMs = targetMs - Date.now()
  if (delayMs > 0 && delayMs <= MAX_TIMEOUT_MS) {
    resetBoundaryTimer = setTimeout(() => {
      resetBoundaryTimer = null
      now.value = new Date()
    }, delayMs)
  }
}

// Reactive clock for countdown — only runs when a reset time is shown,
// to avoid creating many idle timers across large account lists.
const now = ref(new Date())
const { pause: pauseClock, resume: resumeClock } = useIntervalFn(
  () => {
    now.value = new Date()
    if (!resetBoundaryTimer) {
      scheduleResetBoundaryTimer()
    }
  },
  60_000,
  { immediate: false },
)
const syncClock = () => {
  if (!props.resetsAt || (typeof document !== 'undefined' && document.hidden)) {
    pauseClock()
    clearResetBoundaryTimer()
    return
  }
  now.value = new Date()
  resumeClock()
  scheduleResetBoundaryTimer()
}
syncClock()
const onVisibilityChange = () => {
  syncClock()
}
onMounted(() => document.addEventListener('visibilitychange', onVisibilityChange))
onUnmounted(() => {
  clearResetBoundaryTimer()
  document.removeEventListener('visibilitychange', onVisibilityChange)
})
watch(
  () => props.resetsAt,
  () => {
    syncClock()
  },
)

// Label background colors
const labelClass = computed(() => {
  const colors = {
    indigo: 'bg-indigo-100 text-indigo-700 dark:bg-indigo-900/40 dark:text-indigo-300',
    emerald: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-300',
    purple: 'bg-purple-100 text-purple-700 dark:bg-purple-900/40 dark:text-purple-300',
    amber: 'bg-amber-100 text-amber-700 dark:bg-amber-900/40 dark:text-amber-300'
  }
  return colors[props.color]
})

const boundedPercent = computed(() => Math.min(100, Math.max(0, props.utilization)))
const severity = computed(() => {
  if (props.remainingCapacity) {
    if (boundedPercent.value <= 20) return 'critical'
    if (boundedPercent.value <= 50) return 'warning'
  } else {
    if (props.utilization >= 100) return 'critical'
    if (props.utilization >= 80) return 'warning'
  }
  return 'normal'
})

const barClass = computed(() => (props.remainingCapacity ? {
  critical: 'bg-red-700 dark:bg-red-400',
  warning: 'bg-amber-700 dark:bg-amber-400',
  normal: 'bg-green-700 dark:bg-green-400'
} : {
  critical: 'bg-red-500', warning: 'bg-amber-500', normal: 'bg-green-500'
})[severity.value])

const textClass = computed(() => ({
  critical: 'text-red-600 dark:text-red-400',
  warning: props.remainingCapacity ? 'text-amber-700 dark:text-amber-400' : 'text-amber-600 dark:text-amber-400',
  normal: 'text-gray-600 dark:text-gray-400'
})[severity.value])

const barWidth = computed(() => `${boundedPercent.value}%`)
const displayPercent = computed(() => {
  const percent = Math.round(props.remainingCapacity ? boundedPercent.value : props.utilization)
  return percent > 999 ? '>999%' : `${percent}%`
})

const showIdleReset = computed(() => !props.remainingCapacity && props.showNowWhenIdle && props.utilization <= 0)
const shouldShowResetTime = computed(() => Boolean(props.resetsAt || showIdleReset.value))

// Format reset time
const formatResetTime = computed(() => {
  if (!props.resetsAt) {
    // Idle rolling window without a known reset time: treat as immediately available.
    return showIdleReset.value ? t('usage.resetNow') : '-'
  }

  const date = new Date(props.resetsAt)
  const diffMs = date.getTime() - now.value.getTime()

  // resetsAt 已过期 (< 0)：非 remainingCapacity 模式下 utilization>0 说明后端窗口数据还没刷新，
  // 显示「待刷新」以区别于恰好到点 (=== 0) 或真正可用的「现在」。
  if (diffMs < 0) {
    return !props.remainingCapacity && props.utilization > 0
      ? t('usage.resetPending')
      : t('usage.resetNow')
  }
  if (diffMs === 0) {
    return t('usage.resetNow')
  }

  const diffHours = Math.floor(diffMs / (1000 * 60 * 60))
  const diffMins = Math.floor((diffMs % (1000 * 60 * 60)) / (1000 * 60))

  if (diffHours >= 24) {
    const days = Math.floor(diffHours / 24)
    return `${days}d ${diffHours % 24}h`
  } else if (diffHours > 0) {
    return `${diffHours}h ${diffMins}m`
  } else {
    return `${diffMins}m`
  }
})

// Window stats formatters
const formatRequests = computed(() => {
  if (!props.windowStats) return ''
  return formatCompactNumber(props.windowStats.requests, { allowBillions: false })
})

const formatTokens = computed(() => {
  if (!props.windowStats) return ''
  return formatCompactNumber(props.windowStats.tokens)
})

const formatAccountCost = computed(() => {
  if (!props.windowStats) return '0.00'
  return props.windowStats.cost.toFixed(2)
})

const formatUserCost = computed(() => {
  if (!props.windowStats || props.windowStats.user_cost == null) return '0.00'
  return props.windowStats.user_cost.toFixed(2)
})

const estimatedWeeklyCost = computed<number | null>(() => {
  if (!props.showEstimatedWeeklyCost) return null
  const cost = props.windowStats?.cost
  const utilization = props.utilization
  if (
    typeof cost !== 'number' ||
    !Number.isFinite(cost) ||
    cost <= 0 ||
    typeof utilization !== 'number' ||
    !Number.isFinite(utilization) ||
    utilization <= 0
  ) {
    return null
  }
  const estimated = (cost * 100) / utilization
  if (!Number.isFinite(estimated) || estimated <= 0) return null
  return estimated
})

const formatEstimatedWeeklyCost = computed(() => estimatedWeeklyCost.value?.toFixed(2) ?? '')

</script>
