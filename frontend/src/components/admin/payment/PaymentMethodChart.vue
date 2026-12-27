<template>
  <div class="card p-4" data-testid="payment-method-chart">
    <div class="mb-4 flex items-center justify-between gap-2">
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
        {{ t('payment.admin.paymentDistribution') }}
      </h3>
      <span v-if="currency" class="rounded bg-gray-100 px-2 py-0.5 text-xs font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-300">
        {{ currency }}
      </span>
    </div>
    <div
      v-if="!rows.length"
      class="flex h-32 items-center justify-center text-sm text-gray-500 dark:text-gray-400"
    >
      {{ t('payment.admin.noData') }}
    </div>
    <div v-else class="space-y-3">
      <div v-for="method in rows" :key="method.type" class="space-y-1">
        <div class="flex items-center justify-between">
          <div class="flex items-center gap-2">
            <span :class="['inline-block h-3 w-3 rounded-full', colorMap[method.type] || 'bg-gray-400']"></span>
            <span class="text-sm text-gray-700 dark:text-gray-300">
              {{ t('payment.methods.' + method.type, method.type) }}
            </span>
          </div>
          <div class="text-right">
            <span class="text-sm font-medium text-gray-900 dark:text-white">
              {{ formatPaymentAmount(method.value, currency, locale) }}
            </span>
            <span class="ml-2 text-xs text-gray-500 dark:text-gray-400">
              ({{ method.count }})
            </span>
          </div>
        </div>
        <div class="h-2 w-full overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
          <div
            :class="['h-full rounded-full transition-all', barColorMap[method.type] || 'bg-gray-400']"
            :style="{ width: barWidth(method.value) + '%' }"
          ></div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { PaymentMethodStat } from '@/types/payment'
import { formatPaymentAmount } from '@/components/payment/currency'
import { getCurrencyAmount } from './dashboardCurrency'

const { t, locale } = useI18n()

const props = defineProps<{
  methods: PaymentMethodStat[]
  currency: string
}>()

const colorMap: Record<string, string> = {
  alipay: 'bg-blue-500',
  wxpay: 'bg-green-500',
  alipay_direct: 'bg-blue-400',
  wxpay_direct: 'bg-green-400',
  stripe: 'bg-purple-500',
  airwallex: 'bg-indigo-500',
}

const barColorMap: Record<string, string> = {
  alipay: 'bg-blue-500',
  wxpay: 'bg-green-500',
  alipay_direct: 'bg-blue-400',
  wxpay_direct: 'bg-green-400',
  stripe: 'bg-purple-500',
  airwallex: 'bg-indigo-500',
}

const rows = computed(() => {
  if (!props.methods?.length || !props.currency) return []
  return props.methods
    .map((m) => ({
      type: m.type,
      value: getCurrencyAmount(m.amount, props.currency),
      count: Number(m.count) || 0,
    }))
    .filter((m) => m.value > 0 || !props.methods.some((x) => getCurrencyAmount(x.amount, props.currency) > 0))
    .sort((a, b) => b.value - a.value || a.type.localeCompare(b.type))
})

const maxAmount = computed(() => {
  if (!rows.value.length) return 1
  return Math.max(...rows.value.map(m => m.value), 1)
})

function barWidth(amount: number): number {
  if (!Number.isFinite(amount) || amount <= 0) return 0
  return Math.min((amount / maxAmount.value) * 100, 100)
}
</script>
