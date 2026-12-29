<template>
  <div class="min-w-[230px] space-y-1 text-xs whitespace-nowrap" data-testid="opencode-go-usage-cell">
    <div class="flex min-w-0 items-center justify-between gap-2">
      <div class="flex min-w-0 items-center gap-1.5">
        <span class="font-medium text-gray-700 dark:text-gray-200">{{ t('admin.accounts.opencodeGo.title') }}</span>
        <span
          v-if="isForbidden"
          data-testid="opencode-go-forbidden"
          role="status"
          class="rounded bg-amber-100 px-1.5 py-0.5 text-[10px] font-medium text-amber-800 dark:bg-amber-900/30 dark:text-amber-300"
          :title="t('admin.accounts.opencodeGo.forbiddenHint')"
        >
          {{ t('admin.accounts.opencodeGo.forbidden') }}
        </span>
        <span
          v-else-if="snapshot?.status === 'unauthorized'"
          data-testid="opencode-go-unauthorized"
          class="rounded bg-red-100 px-1.5 py-0.5 text-[10px] font-medium text-red-700 dark:bg-red-900/30 dark:text-red-300"
        >
          {{ t('admin.accounts.opencodeGo.unauthorized') }}
        </span>
        <span
          v-else-if="snapshot?.status === 'failed'"
          data-testid="opencode-go-failed"
          class="rounded bg-amber-100 px-1.5 py-0.5 text-[10px] font-medium text-amber-800 dark:bg-amber-900/30 dark:text-amber-300"
        >
          {{ t('admin.accounts.opencodeGo.failed') }}
        </span>
      </div>

      <div class="flex shrink-0 items-center gap-1">
        <button
          v-if="canManage"
          type="button"
          data-testid="opencode-go-refresh"
          class="rounded px-1.5 py-0.5 text-pink-600 hover:bg-pink-50 disabled:cursor-wait disabled:opacity-50 dark:text-pink-300 dark:hover:bg-dark-700"
          :disabled="refreshing"
          :aria-label="t('admin.accounts.opencodeGo.refresh')"
          @click="handleRefresh"
        >
          {{ refreshing ? t('admin.accounts.opencodeGo.refreshing') : t('admin.accounts.opencodeGo.refresh') }}
        </button>
        <button
          v-else
          type="button"
          data-testid="opencode-go-query"
          class="rounded px-1.5 py-0.5 text-pink-600 hover:bg-pink-50 disabled:cursor-wait disabled:opacity-50 dark:text-pink-300 dark:hover:bg-dark-700"
          :disabled="loading"
          :aria-label="t('admin.accounts.opencodeGo.query')"
          @click="handleQuery"
        >
          {{ loading ? t('admin.accounts.opencodeGo.refreshing') : t('admin.accounts.opencodeGo.query') }}
        </button>
      </div>
    </div>

    <div v-if="windows.length" class="space-y-1">
      <UsageProgressBar
        v-for="window in windows"
        :key="window.id"
        :data-testid="`opencode-go-window-${window.id}`"
        :label="window.label"
        :utilization="window.percent"
        :resets-at="window.resetsAt"
        :color="window.color"
        label-width="wide"
      >
        <template #reset="{ countdown }">
          <button
            v-if="window.resetsAt"
            type="button"
            class="shrink-0 whitespace-nowrap rounded px-1 text-[10px] text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700"
            :aria-label="t('admin.accounts.opencodeGo.resetsAt', { time: formatDateTimeToMinute(window.resetsAt, locale) })"
            :aria-pressed="showAbsoluteReset[window.id]"
            @click="showAbsoluteReset[window.id] = !showAbsoluteReset[window.id]"
          >
            <time :datetime="window.resetsAt">{{ showAbsoluteReset[window.id] ? formatDateTimeToMinute(window.resetsAt, locale) : countdown }}</time>
          </button>
        </template>
      </UsageProgressBar>
    </div>

    <p v-if="isForbidden" role="status" class="whitespace-normal text-[11px] text-amber-700 dark:text-amber-300" data-testid="opencode-go-forbidden-hint">
      {{ t('admin.accounts.opencodeGo.forbiddenHint') }}
    </p>
    <p v-if="errorMessage" role="alert" class="whitespace-normal text-[11px] text-red-600 dark:text-red-400" data-testid="opencode-go-error">
      {{ errorMessage }}
    </p>
    <p v-else-if="!isForbidden && !windows.length" class="text-[11px] text-gray-400" data-testid="opencode-go-empty">
      {{ loading ? t('admin.accounts.opencodeGo.refreshing') : t('admin.accounts.opencodeGo.noData') }}
    </p>

    <div v-if="canManage" class="flex items-center justify-between gap-2 pt-0.5 text-[11px] text-gray-500 dark:text-gray-400">
      <label class="inline-flex cursor-pointer items-center gap-1.5 select-none">
        <input
          type="checkbox"
          data-testid="opencode-go-auto-refresh-toggle"
          class="h-3.5 w-3.5 rounded border-gray-300 text-pink-600 focus:ring-pink-500 disabled:opacity-50"
          :checked="autoRefreshEnabled"
          :disabled="toggling"
          @change="handleToggleAutoRefresh"
        />
        <span>{{ t('admin.accounts.opencodeGo.autoRefresh') }}</span>
      </label>
      <span v-if="snapshot?.fetched_at" class="truncate text-[10px] text-gray-400">
        {{ formatDateTimeToMinute(snapshot.fetched_at, locale) }}
      </span>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { Account, OpenCodeGoUsageState } from '@/types'
import { formatDateTimeToMinute } from '@/utils/format'
import { extractApiErrorCode, extractApiErrorMessage, extractApiErrorMetadata } from '@/utils/apiError'
import { isForbiddenOpenCodeGoSnapshot } from '@/utils/opencodeGoUsage'
import UsageProgressBar from './UsageProgressBar.vue'

const props = withDefaults(defineProps<{
  account: Account
  canManage?: boolean
}>(), {
  canManage: false,
})

const emit = defineEmits<{
  'account-updated': [account: Account]
  'group-state-changed': [account: Account]
}>()

const { t, locale } = useI18n()
const localState = ref<OpenCodeGoUsageState | null>(props.account.opencode_go_usage ?? null)
const loading = ref(false)
const refreshing = ref(false)
const toggling = ref(false)
const errorMessage = ref('')
const showAbsoluteReset = reactive<Record<'5h' | '7d' | '1m', boolean>>({
  '5h': false,
  '7d': false,
  '1m': false,
})

let controller: AbortController | null = null
let requestSequence = 0
let querySeq = 0
let refreshSeq = 0
let toggleSeq = 0

watch(
  () => props.account.opencode_go_usage,
  (next) => {
    localState.value = next ?? null
  },
)

watch(
  () => props.account.id,
  () => {
    requestSequence++
    querySeq++
    refreshSeq++
    toggleSeq++
    controller?.abort()
    controller = null
    errorMessage.value = ''
    loading.value = false
    refreshing.value = false
    toggling.value = false
    localState.value = props.account.opencode_go_usage ?? null
  },
)

onBeforeUnmount(() => {
  requestSequence++
  querySeq++
  refreshSeq++
  toggleSeq++
  controller?.abort()
  controller = null
})

const snapshot = computed(() => localState.value?.snapshot ?? null)
const autoRefreshEnabled = computed(() => Boolean(localState.value?.auto_refresh_enabled))
const isForbidden = computed(() => isForbiddenOpenCodeGoSnapshot(snapshot.value))

const normalizeReset = (raw: string | undefined): string | null => {
  if (!raw) return null
  const ms = Date.parse(raw)
  if (!Number.isFinite(ms) || ms <= 0) return null
  return raw
}

const windows = computed(() => {
  const data = snapshot.value?.data
  if (!data) return []
  const items: Array<{ id: '5h' | '7d' | '1m'; label: string; percent: number; resetsAt: string | null; color: 'indigo' | 'emerald' | 'purple' }> = []
  const push = (id: '5h' | '7d' | '1m', label: string, color: 'indigo' | 'emerald' | 'purple', win?: { status?: string; percent?: number; resets_at?: string }) => {
    if (!win || typeof win.percent !== 'number' || !Number.isFinite(win.percent)) return
    const resetsAt = normalizeReset(win.resets_at)
    if (!win.status && win.percent === 0 && !resetsAt) return
    items.push({ id, label, percent: win.percent, resetsAt, color })
  }
  push('5h', '5h', 'indigo', data.rolling)
  push('7d', '7d', 'emerald', data.weekly)
  push('1m', '1m', 'purple', data.monthly)
  return items
})

const applyState = (state: OpenCodeGoUsageState, notifyGroup = false) => {
  if (state.account_id !== props.account.id) return
  localState.value = state
  const updatedAccount: Account = { ...props.account, opencode_go_usage: state }
  emit('account-updated', updatedAccount)
  if (notifyGroup) emit('group-state-changed', updatedAccount)
}

const formatActionError = (err: unknown, fallbackKey: string): string => {
  const code = extractApiErrorCode(err)
  if (code === 'OPENCODE_GO_USAGE_REFRESH_RATE_LIMITED') {
    const metadata = extractApiErrorMetadata(err)
    const rawSeconds = metadata?.retry_after_seconds
    const seconds = Number(rawSeconds)
    if (Number.isFinite(seconds) && seconds > 0) {
      return t('admin.accounts.opencodeGo.rateLimitedWithSeconds', { seconds: Math.ceil(seconds) })
    }
    return t('admin.accounts.opencodeGo.rateLimited')
  }
  return extractApiErrorMessage(err, t(fallbackKey))
}

const abortPendingQuery = () => {
  if (controller) {
    controller.abort()
    controller = null
    querySeq++
    loading.value = false
  }
}

const handleQuery = async () => {
  if (loading.value) return
  abortPendingQuery()
  const currentController = new AbortController()
  controller = currentController
  const seq = ++requestSequence
  const opSeq = ++querySeq
  const targetAccountId = props.account.id
  loading.value = true
  errorMessage.value = ''
  try {
    const state = await adminAPI.accounts.getOpenCodeGoUsage(targetAccountId, currentController.signal)
    if (seq === requestSequence && !currentController.signal.aborted && targetAccountId === props.account.id) {
      applyState(state)
    }
  } catch (err) {
    if (seq === requestSequence && !currentController.signal.aborted && targetAccountId === props.account.id) {
      errorMessage.value = formatActionError(err, 'admin.accounts.opencodeGo.queryFailed')
    }
  } finally {
    if (opSeq === querySeq && targetAccountId === props.account.id) {
      loading.value = false
      controller = null
    }
  }
}

const handleRefresh = async () => {
  if (refreshing.value || !props.canManage) return
  abortPendingQuery()
  const seq = ++requestSequence
  const opSeq = ++refreshSeq
  const targetAccountId = props.account.id
  refreshing.value = true
  errorMessage.value = ''
  try {
    const state = await adminAPI.accounts.refreshOpenCodeGoUsage(targetAccountId)
    if (seq === requestSequence && targetAccountId === props.account.id) {
      applyState(state, true)
    }
  } catch (err) {
    if (seq === requestSequence && targetAccountId === props.account.id) {
      errorMessage.value = formatActionError(err, 'admin.accounts.opencodeGo.refreshFailed')
    }
  } finally {
    if (opSeq === refreshSeq && targetAccountId === props.account.id) {
      refreshing.value = false
    }
  }
}

const handleToggleAutoRefresh = async (event: Event) => {
  if (toggling.value || !props.canManage) return
  const input = event.target as HTMLInputElement
  const previous = autoRefreshEnabled.value
  const next = input.checked
  abortPendingQuery()
  const seq = ++requestSequence
  const opSeq = ++toggleSeq
  const targetAccountId = props.account.id
  toggling.value = true
  errorMessage.value = ''
  try {
    const state = await adminAPI.accounts.setOpenCodeGoUsageAutoRefresh(targetAccountId, next)
    if (seq === requestSequence && targetAccountId === props.account.id) {
      applyState(state, true)
    }
  } catch (err) {
    if (seq === requestSequence && targetAccountId === props.account.id) {
      input.checked = previous
      errorMessage.value = formatActionError(err, 'admin.accounts.opencodeGo.toggleFailed')
    }
  } finally {
    if (opSeq === toggleSeq && targetAccountId === props.account.id) {
      toggling.value = false
    }
  }
}
</script>
