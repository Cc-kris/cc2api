<template>
  <AppLayout>
    <div class="space-y-6">
      <!-- Header with Currency & Day Switchers -->
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div
          v-if="currencies.length > 0"
          class="flex flex-wrap items-center gap-2"
          data-testid="dashboard-currency-tabs"
        >
          <span class="text-xs font-medium text-gray-500 dark:text-gray-400">
            {{ t('payment.admin.currencyLabel') }}
          </span>
          <div class="flex rounded-lg border border-gray-200 dark:border-dark-600">
            <button
              v-for="code in currencies"
              :key="code"
              type="button"
              :data-testid="`currency-tab-${code}`"
              class="px-3 py-1.5 text-xs font-medium transition-colors first:rounded-l-lg last:rounded-r-lg"
              :class="activeCurrency === code
                ? 'bg-primary-600 text-white'
                : 'text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700'"
              @click="activeCurrency = code"
            >
              {{ code }}
            </button>
          </div>
        </div>
        <div v-else></div>
        <div class="flex items-center gap-2">
          <div class="flex rounded-lg border border-gray-200 dark:border-dark-600">
            <button
              v-for="d in DAYS_OPTIONS"
              :key="d"
              type="button"
              class="px-3 py-1.5 text-xs font-medium transition-colors first:rounded-l-lg last:rounded-r-lg"
              :class="days === d
                ? 'bg-primary-600 text-white'
                : 'text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700'"
              @click="days = d"
            >
              {{ d }}{{ t('payment.admin.daySuffix') }}
            </button>
          </div>
          <button @click="loadDashboard" :disabled="loading" class="btn btn-secondary" :title="t('common.refresh')">
            <Icon name="refresh" size="md" :class="loading ? 'animate-spin' : ''" />
          </button>
        </div>
      </div>

      <!-- Dashboard Content -->
      <div v-if="loading" class="flex items-center justify-center py-12">
        <LoadingSpinner />
      </div>
      <template v-else-if="stats">
        <OrderStatsCards :stats="stats" />
        <DailyRevenueChart
          :data="stats.daily_series || []"
          :currency="activeCurrency"
          :loading="loading"
        />
        <div class="grid grid-cols-1 gap-6 lg:grid-cols-2">
          <PaymentMethodChart
            :methods="stats.payment_methods || []"
            :currency="activeCurrency"
          />
          <TopUsersLeaderboard
            :users-by-currency="stats.top_users || {}"
            :currency="activeCurrency"
          />
        </div>
      </template>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { ref, computed, watch, onMounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminPaymentAPI } from '@/api/admin/payment'
import { extractI18nErrorMessage } from '@/utils/apiError'
import type { DashboardStats } from '@/types/payment'
import AppLayout from '@/components/layout/AppLayout.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import Icon from '@/components/icons/Icon.vue'
import OrderStatsCards from '@/components/admin/payment/OrderStatsCards.vue'
import DailyRevenueChart from '@/components/admin/payment/DailyRevenueChart.vue'
import PaymentMethodChart from '@/components/admin/payment/PaymentMethodChart.vue'
import TopUsersLeaderboard from '@/components/admin/payment/TopUsersLeaderboard.vue'
import { listDashboardCurrencies } from '@/components/admin/payment/dashboardCurrency'

const { t } = useI18n()
const appStore = useAppStore()

const DAYS_OPTIONS = [7, 30, 90] as const
const days = ref<number>(30)
const loading = ref(false)
const stats = ref<DashboardStats | null>(null)
const activeCurrency = ref('')

const currencies = computed(() => listDashboardCurrencies(stats.value))

watch(currencies, (list) => {
  if (!list.length) {
    activeCurrency.value = ''
    return
  }
  if (!activeCurrency.value || !list.includes(activeCurrency.value)) {
    activeCurrency.value = list[0]
  }
}, { immediate: true })

async function loadDashboard() {
  loading.value = true
  try {
    const res = await adminPaymentAPI.getDashboard(days.value)
    stats.value = res.data
  } catch (err: unknown) {
    appStore.showError(extractI18nErrorMessage(err, t, 'payment.errors', t('common.error')))
  } finally {
    loading.value = false
  }
}

watch(days, () => loadDashboard())
onMounted(() => loadDashboard())
</script>
