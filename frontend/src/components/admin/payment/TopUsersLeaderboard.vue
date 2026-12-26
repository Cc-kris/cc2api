<template>
  <div class="card p-4" data-testid="top-users-leaderboard">
    <div class="mb-4 flex items-center justify-between gap-2">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
        {{ t('payment.admin.topUsers') }}
      </h3>
      <span v-if="currency" class="rounded bg-gray-100 px-2 py-0.5 text-xs font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-300">
        {{ currency }}
      </span>
    </div>
    <div
      v-if="!users.length"
      class="flex h-32 items-center justify-center text-sm text-gray-500 dark:text-gray-400"
    >
      {{ t('payment.admin.noData') }}
    </div>
    <div v-else class="space-y-2">
      <div
        v-for="(user, idx) in users"
        :key="user.user_id"
        class="flex items-center justify-between rounded-lg px-3 py-2 hover:bg-gray-50 dark:hover:bg-dark-700"
      >
        <div class="flex items-center gap-3">
          <span
            :class="[
              'flex h-6 w-6 items-center justify-center rounded-full text-xs font-bold',
              rankClass(idx),
            ]"
          >
            {{ idx + 1 }}
          </span>
          <span class="text-sm text-gray-700 dark:text-gray-300">{{ user.email }}</span>
        </div>
        <span class="text-sm font-medium text-gray-900 dark:text-white">
          {{ formatPaymentAmount(Number(user.amount) || 0, currency, locale) }}
        </span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { TopUserStat, TopUsersByCurrency } from '@/types/payment'
import { formatPaymentAmount } from '@/components/payment/currency'

const { t, locale } = useI18n()

const props = defineProps<{
  usersByCurrency: TopUsersByCurrency
  currency: string
}>()

const users = computed<TopUserStat[]>(() => {
  if (!props.usersByCurrency || !props.currency) return []
  const target = props.currency.trim().toUpperCase()
  for (const [key, list] of Object.entries(props.usersByCurrency)) {
    if (key.trim().toUpperCase() === target && Array.isArray(list)) {
      return list
    }
  }
  return []
})

function rankClass(idx: number): string {
  if (idx === 0) return 'bg-yellow-100 text-yellow-700 dark:bg-yellow-900/30 dark:text-yellow-400'
  if (idx === 1) return 'bg-gray-200 text-gray-600 dark:bg-gray-700 dark:text-gray-300'
  if (idx === 2) return 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-400'
  return 'bg-gray-100 text-gray-500 dark:bg-dark-700 dark:text-gray-400'
}
</script>
