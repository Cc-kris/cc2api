<template>
  <div class="space-y-4">
    <div class="card p-4">
      <div class="flex flex-wrap items-end gap-4">
        <div class="w-full sm:w-auto sm:min-w-[180px]">
          <label class="input-label">{{ t('usage.statsPanel.group') }}</label>
          <Select v-model="selectedGroupId" :options="groupOptions" @change="loadSnapshot" />
        </div>

        <div class="w-full sm:w-auto sm:min-w-[180px]">
          <label class="input-label">{{ t('usage.model') }}</label>
          <Select v-model="selectedModel" :options="modelOptions" searchable @change="loadSnapshot" />
        </div>

        <div class="w-full sm:w-auto sm:min-w-[160px]">
          <label class="input-label">{{ t('usage.type') }}</label>
          <Select v-model="selectedRequestType" :options="requestTypeOptions" @change="loadSnapshot" />
        </div>

        <div class="w-full sm:w-auto sm:min-w-[140px]">
          <label class="input-label">{{ t('admin.dashboard.granularity') }}</label>
          <Select v-model="granularity" :options="granularityOptions" @change="loadSnapshot" />
        </div>

        <div class="ml-auto flex items-center gap-2">
          <button type="button" class="btn btn-secondary btn-sm" :disabled="loading" @click="loadSnapshot">
            {{ t('common.refresh') }}
          </button>
          <button type="button" class="btn btn-secondary btn-sm" @click="resetFilters">
            {{ t('common.reset') }}
          </button>
        </div>
      </div>
    </div>

    <div
      v-if="loadError"
      role="alert"
      data-testid="user-stats-error"
      class="card flex flex-wrap items-center justify-between gap-3 p-4 text-sm text-rose-600 dark:text-rose-400"
    >
      <span>{{ t('usage.statsPanel.failedToLoad') }}</span>
      <button type="button" class="btn btn-secondary btn-sm" @click="loadSnapshot">
        {{ t('common.retry') }}
      </button>
    </div>

    <div v-else class="space-y-4">
      <!-- Trend Chart (reuses existing TokenUsageTrend component) -->
      <TokenUsageTrend :trend-data="trendForChart" :loading="loading" />

      <div class="grid grid-cols-1 gap-4 lg:grid-cols-2">
        <!-- Model Distribution (actual_cost only) -->
        <section class="card p-4" data-testid="user-stats-models">
          <div class="mb-3 flex items-center justify-between gap-2">
            <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
              {{ t('usage.statsPanel.modelDistribution') }}
            </h3>
          </div>
          <div v-if="loading" class="py-8 text-center text-sm text-gray-500 dark:text-gray-400">
            {{ t('common.loading') }}
          </div>
          <div v-else-if="models.length === 0" class="py-8 text-center text-sm text-gray-500 dark:text-gray-400">
            {{ t('usage.statsPanel.empty') }}
          </div>
          <div v-else class="max-h-64 overflow-y-auto">
            <table class="w-full text-xs">
              <thead>
                <tr class="border-b border-gray-200 text-gray-500 dark:border-dark-700 dark:text-gray-400">
                  <th class="pb-2 text-left">{{ t('usage.model') }}</th>
                  <th class="pb-2 text-right">{{ t('usage.totalRequests') }}</th>
                  <th class="pb-2 text-right">{{ t('usage.totalTokens') }}</th>
                  <th class="pb-2 text-right">{{ t('usage.actualCost') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="item in models"
                  :key="item.model"
                  class="border-b border-gray-100 last:border-0 dark:border-dark-800"
                >
                  <td class="max-w-[180px] truncate py-2 font-medium text-gray-900 dark:text-white" :title="item.model">
                    {{ item.model }}
                  </td>
                  <td class="py-2 text-right tabular-nums text-gray-600 dark:text-gray-300">
                    {{ item.requests.toLocaleString() }}
                  </td>
                  <td class="py-2 text-right tabular-nums text-gray-600 dark:text-gray-300">
                    {{ formatTokens(item.total_tokens) }}
                  </td>
                  <td class="py-2 text-right tabular-nums font-medium text-green-700 dark:text-green-300">
                    ${{ formatCost(item.actual_cost) }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>

        <!-- Group Distribution (actual_cost only) -->
        <section class="card p-4" data-testid="user-stats-groups">
          <div class="mb-3 flex items-center justify-between gap-2">
            <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
              {{ t('usage.statsPanel.groupDistribution') }}
            </h3>
          </div>
          <div v-if="loading" class="py-8 text-center text-sm text-gray-500 dark:text-gray-400">
            {{ t('common.loading') }}
          </div>
          <div v-else-if="groups.length === 0" class="py-8 text-center text-sm text-gray-500 dark:text-gray-400">
            {{ t('usage.statsPanel.empty') }}
          </div>
          <div v-else class="max-h-64 overflow-y-auto">
            <table class="w-full text-xs">
              <thead>
                <tr class="border-b border-gray-200 text-gray-500 dark:border-dark-700 dark:text-gray-400">
                  <th class="pb-2 text-left">{{ t('usage.statsPanel.group') }}</th>
                  <th class="pb-2 text-right">{{ t('usage.totalRequests') }}</th>
                  <th class="pb-2 text-right">{{ t('usage.totalTokens') }}</th>
                  <th class="pb-2 text-right">{{ t('usage.actualCost') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="item in groups"
                  :key="item.group_id"
                  class="border-b border-gray-100 last:border-0 dark:border-dark-800"
                >
                  <td class="max-w-[180px] truncate py-2 font-medium text-gray-900 dark:text-white" :title="item.group_name">
                    {{ item.group_name || `#${item.group_id}` }}
                  </td>
                  <td class="py-2 text-right tabular-nums text-gray-600 dark:text-gray-300">
                    {{ item.requests.toLocaleString() }}
                  </td>
                  <td class="py-2 text-right tabular-nums text-gray-600 dark:text-gray-300">
                    {{ formatTokens(item.total_tokens) }}
                  </td>
                  <td class="py-2 text-right tabular-nums font-medium text-green-700 dark:text-green-300">
                    ${{ formatCost(item.actual_cost) }}
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>

      <!-- Inbound Endpoint Distribution (actual_cost only; no upstream endpoints) -->
      <section class="card p-4" data-testid="user-stats-endpoints">
        <div class="mb-3 flex items-center justify-between gap-2">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
            {{ t('usage.statsPanel.endpointDistribution') }}
          </h3>
        </div>
        <div v-if="loading" class="py-8 text-center text-sm text-gray-500 dark:text-gray-400">
          {{ t('common.loading') }}
        </div>
        <div v-else-if="endpoints.length === 0" class="py-8 text-center text-sm text-gray-500 dark:text-gray-400">
          {{ t('usage.statsPanel.empty') }}
        </div>
        <div v-else class="max-h-64 overflow-y-auto">
          <table class="w-full text-xs">
            <thead>
              <tr class="border-b border-gray-200 text-gray-500 dark:border-dark-700 dark:text-gray-400">
                <th class="pb-2 text-left">{{ t('usage.endpoint') }}</th>
                <th class="pb-2 text-right">{{ t('usage.totalRequests') }}</th>
                <th class="pb-2 text-right">{{ t('usage.totalTokens') }}</th>
                <th class="pb-2 text-right">{{ t('usage.actualCost') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr
                v-for="item in endpoints"
                :key="item.endpoint"
                class="border-b border-gray-100 last:border-0 dark:border-dark-800"
              >
                <td class="max-w-[280px] truncate py-2 font-mono text-gray-900 dark:text-white" :title="item.endpoint">
                  {{ item.endpoint || '-' }}
                </td>
                <td class="py-2 text-right tabular-nums text-gray-600 dark:text-gray-300">
                  {{ item.requests.toLocaleString() }}
                </td>
                <td class="py-2 text-right tabular-nums text-gray-600 dark:text-gray-300">
                  {{ formatTokens(item.total_tokens) }}
                </td>
                <td class="py-2 text-right tabular-nums font-medium text-green-700 dark:text-green-300">
                  ${{ formatCost(item.actual_cost) }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { usageAPI } from '@/api'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import TokenUsageTrend from '@/components/charts/TokenUsageTrend.vue'
import { formatCost } from '@/utils/format'
import type {
  TrendDataPoint,
  UsageRequestType,
  UserEndpointStat,
  UserGroupStat,
  UserModelStat,
  UserTrendDataPoint,
} from '@/types'

const props = withDefaults(
  defineProps<{
    active?: boolean
    startDate: string
    endDate: string
    apiKeyId?: number
  }>(),
  {
    active: false,
    apiKeyId: undefined,
  },
)

const { t } = useI18n()

const loading = ref(false)
const loadError = ref(false)

const selectedGroupId = ref<number | null>(null)
const selectedModel = ref<string | null>(null)
const selectedRequestType = ref<UsageRequestType | null>(null)
const granularity = ref<'day' | 'hour'>('day')

const trend = ref<UserTrendDataPoint[]>([])
const models = ref<UserModelStat[]>([])
const groups = ref<UserGroupStat[]>([])
const endpoints = ref<UserEndpointStat[]>([])

// Preserve known filter choices so filtering by one group/model doesn't drop other options.
const knownGroups = ref<UserGroupStat[]>([])
const knownModels = ref<string[]>([])

let reqSeq = 0
let abortController: AbortController | null = null

const groupOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.statsPanel.allGroups') },
  ...knownGroups.value.map((g) => ({
    value: g.group_id,
    label: g.group_name || `#${g.group_id}`,
  })),
])

const modelOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.statsPanel.allModels') },
  ...knownModels.value.map((m) => ({ value: m, label: m })),
])

const requestTypeOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.statsPanel.allTypes') },
  { value: 'ws_v2', label: t('usage.ws') },
  { value: 'stream', label: t('usage.stream') },
  { value: 'sync', label: t('usage.sync') },
  { value: 'cyber_blocked', label: t('usage.cyberBlocked') },
  { value: 'live', label: t('usage.live') },
])

const granularityOptions = computed<SelectOption[]>(() => [
  { value: 'day', label: t('admin.dashboard.day') },
  { value: 'hour', label: t('admin.dashboard.hour') },
])

const trendForChart = computed<TrendDataPoint[]>(() =>
  trend.value.map((point) => ({
    date: point.date,
    requests: point.requests,
    input_tokens: point.input_tokens,
    output_tokens: point.output_tokens,
    cache_creation_tokens: point.cache_creation_tokens,
    cache_read_tokens: point.cache_read_tokens,
    total_tokens: point.total_tokens,
    cost: point.actual_cost,
    actual_cost: point.actual_cost,
    account_cost: 0,
  })),
)

function formatTokens(value: number): string {
  if (value >= 1e9) return `${(value / 1e9).toFixed(2)}B`
  if (value >= 1e6) return `${(value / 1e6).toFixed(2)}M`
  if (value >= 1e3) return `${(value / 1e3).toFixed(2)}K`
  return (value || 0).toLocaleString()
}

function getUserTimezone(): string | undefined {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone
  } catch {
    return undefined
  }
}

async function loadSnapshot() {
  if (!props.active) return
  abortController?.abort()
  const controller = new AbortController()
  abortController = controller
  const seq = ++reqSeq
  loading.value = true
  loadError.value = false
  try {
    const response = await usageAPI.getDashboardSnapshotV2(
      {
        start_date: props.startDate || undefined,
        end_date: props.endDate || undefined,
        timezone: getUserTimezone(),
        granularity: granularity.value,
        api_key_id: props.apiKeyId,
        group_id: selectedGroupId.value ?? undefined,
        model: selectedModel.value || undefined,
        request_type: selectedRequestType.value ?? undefined,
        include_stats: true,
        include_trend: true,
        include_model_stats: true,
        include_group_stats: true,
        include_endpoint_stats: true,
      },
      { signal: controller.signal },
    )
    if (seq !== reqSeq || controller.signal.aborted) return
    trend.value = response.trend || []
    models.value = response.models || []
    groups.value = response.groups || []
    endpoints.value = response.endpoints || []

    if (!selectedGroupId.value && groups.value.length > 0) {
      knownGroups.value = groups.value
    }
    if (!selectedModel.value && models.value.length > 0) {
      knownModels.value = [...new Set(models.value.map((m) => m.model).filter(Boolean))].sort()
    }
  } catch (error: any) {
    if (seq !== reqSeq || controller.signal.aborted) return
    if (error?.name === 'AbortError' || error?.code === 'ERR_CANCELED') return
    loadError.value = true
    trend.value = []
    models.value = []
    groups.value = []
    endpoints.value = []
  } finally {
    if (seq === reqSeq) loading.value = false
  }
}

function resetFilters() {
  selectedGroupId.value = null
  selectedModel.value = null
  selectedRequestType.value = null
  granularity.value = 'day'
  void loadSnapshot()
}

watch(
  [() => props.active, () => props.startDate, () => props.endDate, () => props.apiKeyId],
  ([active]) => {
    if (!active) return
    void loadSnapshot()
  },
  { immediate: true },
)

onUnmounted(() => {
  ++reqSeq
  abortController?.abort()
})
</script>
