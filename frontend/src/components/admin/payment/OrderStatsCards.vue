<template>
  <div class="grid grid-cols-2 gap-4 lg:grid-cols-4">
    <!-- Today Revenue -->
    <div class="card p-4" data-testid="stats-today-revenue">
      <div class="flex items-start gap-3">
        <div class="rounded-lg bg-green-100 p-2 dark:bg-green-900/30">
          <Icon name="dollar" size="md" class="text-green-600 dark:text-green-400" :stroke-width="2" />
        </div>
        <div class="min-w-0 flex-1">
          <p class="text-xs font-medium text-gray-500 dark:text-gray-400">{{ t('payment.admin.todayRevenue') }}</p>
          <div v-if="todayEntries.length" class="mt-0.5 space-y-0.5">
            <p
              v-for="entry in todayEntries"
              :key="entry.currency"
              class="text-lg font-bold leading-tight text-gray-900 dark:text-white"
            >
              {{ entry.formatted }}
              <span class="ml-1 text-xs font-normal text-gray-400">{{ entry.currency }}</span>
            </p>
          </div>
          <p v-else class="text-xl font-bold text-gray-900 dark:text-white">—</p>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
            {{ stats.today_count }} {{ t('payment.admin.orders') }}
          </p>
        </div>
      </div>
    </div>

    <!-- Total Revenue -->
    <div class="card p-4" data-testid="stats-total-revenue">
      <div class="flex items-start gap-3">
        <div class="rounded-lg bg-blue-100 p-2 dark:bg-blue-900/30">
          <Icon name="creditCard" size="md" class="text-blue-600 dark:text-blue-400" :stroke-width="2" />
        </div>
        <div class="min-w-0 flex-1">
          <p class="text-xs font-medium text-gray-500 dark:text-gray-400">{{ t('payment.admin.totalRevenue') }}</p>
          <div v-if="totalEntries.length" class="mt-0.5 space-y-0.5">
            <p
              v-for="entry in totalEntries"
              :key="entry.currency"
              class="text-lg font-bold leading-tight text-gray-900 dark:text-white"
            >
              {{ entry.formatted }}
              <span class="ml-1 text-xs font-normal text-gray-400">{{ entry.currency }}</span>
            </p>
          </div>
          <p v-else class="text-xl font-bold text-gray-900 dark:text-white">—</p>
          <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
            {{ stats.total_count }} {{ t('payment.admin.orders') }}
          </p>
        </div>
      </div>
    </div>

    <!-- Today Orders -->
    <div class="card p-4" data-testid="stats-today-orders">
      <div class="flex items-start gap-3">
        <div class="rounded-lg bg-purple-100 p-2 dark:bg-purple-900/30">
          <Icon name="chart" size="md" class="text-purple-600 dark:text-purple-400" :stroke-width="2" />
        </div>
        <div class="min-w-0 flex-1">
          <p class="text-xs font-medium text-gray-500 dark:text-gray-400">{{ t('payment.admin.todayOrders') }}</p>
          <p class="text-xl font-bold text-gray-900 dark:text-white">{{ stats.today_count }}</p>
          <p v-if="stats.pending_orders != null" class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
            {{ t('payment.admin.pendingOrdersCount', { count: stats.pending_orders }) }}
          </p>
        </div>
      </div>
    </div>

    <!-- Average Amount -->
    <div class="card p-4" data-testid="stats-avg-amount">
      <div class="flex items-start gap-3">
        <div class="rounded-lg bg-amber-100 p-2 dark:bg-amber-900/30">
          <Icon name="chart" size="md" class="text-amber-600 dark:text-amber-400" :stroke-width="2" />
        </div>
        <div class="min-w-0 flex-1">
          <p class="text-xs font-medium text-gray-500 dark:text-gray-400">{{ t('payment.admin.avgAmount') }}</p>
          <div v-if="avgEntries.length" class="mt-0.5 space-y-0.5">
            <p
              v-for="entry in avgEntries"
              :key="entry.currency"
              class="text-lg font-bold leading-tight text-gray-900 dark:text-white"
            >
              {{ entry.formatted }}
              <span class="ml-1 text-xs font-normal text-gray-400">{{ entry.currency }}</span>
            </p>
          </div>
          <p v-else class="text-xl font-bold text-gray-900 dark:text-white">—</p>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { DashboardStats } from '@/types/payment'
import { formatCurrencyBreakdown } from './dashboardCurrency'

const { t, locale } = useI18n()

const props = defineProps<{
  stats: DashboardStats
}>()

const todayEntries = computed(() => formatCurrencyBreakdown(props.stats.today_amount, locale?.value))
const totalEntries = computed(() => formatCurrencyBreakdown(props.stats.total_amount, locale?.value))
const avgEntries = computed(() => formatCurrencyBreakdown(props.stats.avg_amount, locale?.value))
</script>
