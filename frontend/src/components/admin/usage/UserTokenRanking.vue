<template>
  <section class="overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-gray-200 px-4 py-3 dark:border-dark-700">
      <div>
        <h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('usage.tokenRanking.title') }}</h2>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
          {{ t('usage.tokenRanking.range', { start: startDate, end: endDate }) }}
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <select
          v-model="sortBy"
          data-testid="ranking-sort-select"
          class="input h-8 py-1 text-xs"
          :aria-label="t('usage.tokenRanking.sortBy')"
          @change="load"
        >
          <option value="total_tokens">{{ t('usage.totalTokens') }}</option>
          <option value="input_tokens">{{ t('admin.usage.inputTokens') }}</option>
          <option value="output_tokens">{{ t('admin.usage.outputTokens') }}</option>
          <option value="cache_tokens">{{ t('usage.tokenRanking.cacheTokens') }}</option>
          <option value="requests">{{ t('usage.totalRequests') }}</option>
          <option value="actual_cost">{{ t('usage.actualCost') }}</option>
        </select>
        <select
          v-model.number="limit"
          data-testid="ranking-limit-select"
          class="input h-8 py-1 text-xs"
          :aria-label="t('usage.tokenRanking.limit')"
          @change="load"
        >
          <option :value="20">Top 20</option>
          <option :value="50">Top 50</option>
          <option :value="100">Top 100</option>
          <option :value="200">Top 200</option>
        </select>
        <button class="btn btn-secondary btn-sm" type="button" :disabled="loading" @click="load">
          {{ loading ? t('common.loading') : t('common.refresh') }}
        </button>
      </div>
    </div>

    <div v-if="loading" class="p-8 text-center text-sm text-gray-500 dark:text-gray-400">{{ t('common.loading') }}</div>
    <div v-else-if="error" class="p-8 text-center text-sm text-rose-600 dark:text-rose-400">{{ t('usage.tokenRanking.failed') }}</div>
    <div v-else-if="items.length === 0" class="p-8 text-center text-sm text-gray-500 dark:text-gray-400">{{ t('usage.tokenRanking.empty') }}</div>
    <div v-else class="overflow-x-auto">
      <table class="min-w-full divide-y divide-gray-200 text-sm dark:divide-dark-700">
        <thead class="bg-gray-50 text-left text-xs uppercase tracking-wide text-gray-500 dark:bg-dark-800/60 dark:text-gray-400">
          <tr>
            <th class="px-4 py-3">#</th>
            <th class="px-4 py-3">{{ t('usage.tokenRanking.user') }}</th>
            <th class="px-4 py-3 text-right">{{ t('admin.usage.inputTokens') }}</th>
            <th class="px-4 py-3 text-right">{{ t('admin.usage.outputTokens') }}</th>
            <th class="px-4 py-3 text-right">{{ t('usage.tokenRanking.cacheTokens') }}</th>
            <th class="px-4 py-3 text-right">{{ t('usage.totalTokens') }}</th>
            <th class="px-4 py-3 text-right">{{ t('usage.totalRequests') }}</th>
            <th class="px-4 py-3 text-right">{{ t('usage.actualCost') }}</th>
          </tr>
        </thead>
        <tbody class="divide-y divide-gray-100 dark:divide-dark-800">
          <tr v-for="(item, index) in items" :key="item.user_id" class="hover:bg-gray-50 dark:hover:bg-dark-800/60">
            <td class="px-4 py-3">
              <span
                class="inline-flex h-6 w-6 items-center justify-center rounded-full text-xs font-semibold"
                :class="rankBadgeClass(index)"
              >
                {{ index + 1 }}
              </span>
            </td>
            <td class="px-4 py-3">
              <div class="flex items-center gap-2">
                <button
                  type="button"
                  class="font-medium text-primary-700 underline decoration-dashed underline-offset-2 transition-colors hover:text-primary-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-primary-300 dark:hover:text-primary-200"
                  @click="$emit('userClick', item.user_id, item.email || undefined)"
                >
                  {{ item.email || `#${item.user_id}` }}
                </button>
                <span
                  v-if="!item.email"
                  data-testid="ranking-deleted-user-badge"
                  class="inline-flex items-center rounded bg-rose-100 px-1.5 py-0.5 text-[10px] font-medium text-rose-700 dark:bg-rose-500/20 dark:text-rose-300"
                >
                  {{ t('admin.usage.deletedUser') }}
                </span>
              </div>
            </td>
            <td class="px-4 py-3 text-right tabular-nums text-gray-700 dark:text-gray-300">{{ formatNumber(item.input_tokens ?? 0) }}</td>
            <td class="px-4 py-3 text-right tabular-nums text-gray-700 dark:text-gray-300">{{ formatNumber(item.output_tokens ?? 0) }}</td>
            <td class="px-4 py-3 text-right tabular-nums text-gray-700 dark:text-gray-300">{{ formatNumber(item.cache_tokens ?? 0) }}</td>
            <td class="px-4 py-3 text-right tabular-nums font-medium text-gray-900 dark:text-white">{{ formatNumber(item.total_tokens) }}</td>
            <td class="px-4 py-3 text-right tabular-nums text-gray-600 dark:text-gray-300">{{ formatNumber(item.requests) }}</td>
            <td class="px-4 py-3 text-right tabular-nums text-green-700 dark:text-green-300">{{ formatCost(item.actual_cost) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getUserBreakdown, type UserBreakdownSortBy } from '@/api/admin/dashboard'
import { formatCost } from '@/utils/format'
import type { UsageRequestType, UserBreakdownItem } from '@/types'

const props = withDefaults(
  defineProps<{
    startDate: string
    endDate: string
    userId?: number
    apiKeyId?: number
    accountId?: number
    groupId?: number
    model?: string
    requestType?: UsageRequestType
    stream?: boolean
    nativeCompactionV2?: boolean | null
    billingType?: number | null
    active?: boolean
    refreshKey?: number
  }>(),
  {
    active: false,
    userId: undefined,
    apiKeyId: undefined,
    accountId: undefined,
    groupId: undefined,
    model: undefined,
    requestType: undefined,
    stream: undefined,
    nativeCompactionV2: null,
    billingType: null,
    refreshKey: 0,
  },
)

defineEmits<{
  (event: 'userClick', userId: number, email?: string): void
}>()

const { t } = useI18n()
const items = ref<UserBreakdownItem[]>([])
const loading = ref(false)
const error = ref(false)
const loaded = ref(false)
const sortBy = ref<UserBreakdownSortBy>('total_tokens')
const limit = ref<number>(50)
let reqSeq = 0

const formatNumber = (value: number) => new Intl.NumberFormat().format(value || 0)

function rankBadgeClass(index: number): string {
  if (index === 0) return 'bg-amber-100 text-amber-800 dark:bg-amber-500/20 dark:text-amber-300'
  if (index === 1) return 'bg-gray-200 text-gray-800 dark:bg-gray-600/40 dark:text-gray-200'
  if (index === 2) return 'bg-orange-100 text-orange-800 dark:bg-orange-500/20 dark:text-orange-300'
  return 'text-gray-500 dark:text-gray-400'
}

const load = async () => {
  const seq = ++reqSeq
  loading.value = true
  error.value = false
  try {
    const response = await getUserBreakdown({
      start_date: props.startDate,
      end_date: props.endDate,
      user_id: props.userId,
      api_key_id: props.apiKeyId,
      account_id: props.accountId,
      group_id: props.groupId,
      model: props.model,
      request_type: props.requestType,
      stream: props.stream,
      native_compaction_v2: props.nativeCompactionV2,
      billing_type: props.billingType,
      sort_by: sortBy.value,
      limit: limit.value,
    })
    if (seq !== reqSeq) return
    items.value = response.users || []
    loaded.value = true
  } catch {
    if (seq !== reqSeq) return
    error.value = true
  } finally {
    if (seq === reqSeq) loading.value = false
  }
}

watch(
  () =>
    [
      props.active,
      props.startDate,
      props.endDate,
      props.userId,
      props.apiKeyId,
      props.accountId,
      props.groupId,
      props.model,
      props.requestType,
      props.stream,
      props.nativeCompactionV2,
      props.billingType,
      props.refreshKey,
    ] as const,
  (next, previous) => {
    if (!next[0]) return
    const filterChanged = previous && next.slice(1).some((value, idx) => value !== previous[idx + 1])
    if (!loaded.value || filterChanged) void load()
  },
  { immediate: true },
)

onUnmounted(() => {
  ++reqSeq
})
</script>
