<template>
  <BaseDialog
    :show="show"
    :title="dialogTitle"
    width="normal"
    :close-on-click-outside="!submitting"
    :close-on-escape="!submitting"
    @close="handleClose"
  >
    <div class="space-y-4" data-test="bulk-subscription-dialog">
      <p class="text-sm text-gray-600 dark:text-gray-300">
        {{ t('admin.subscriptions.bulk.selectedSummary', { count: uniqueIds.length }) }}
      </p>

      <div
        v-if="exceedsLimit"
        class="rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-800/50 dark:bg-red-900/20 dark:text-red-300"
        data-test="bulk-subscription-limit-error"
      >
        {{ t('admin.subscriptions.bulk.maxSelectionError', { max: MAX_BULK_SUBSCRIPTION_ACTIONS }) }}
      </div>

      <!-- Extend form -->
      <div v-if="action === 'extend'" class="space-y-2">
        <label class="input-label" for="bulk-extend-days">
          {{ t('admin.subscriptions.bulk.adjustDaysLabel') }}
        </label>
        <input
          id="bulk-extend-days"
          v-model.number="extendDays"
          type="number"
          step="1"
          :min="-MAX_SUBSCRIPTION_ADJUST_DAYS"
          :max="MAX_SUBSCRIPTION_ADJUST_DAYS"
          class="input"
          :disabled="submitting"
          data-test="bulk-subscription-days-input"
        />
        <p class="input-hint">{{ t('admin.subscriptions.bulk.adjustDaysHint') }}</p>
      </div>

      <!-- Reset quota form -->
      <div v-else-if="action === 'reset_quota'" class="space-y-3">
        <p class="text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.subscriptions.bulk.resetWindowsLabel') }}
        </p>
        <div class="space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-700">
          <label class="flex cursor-pointer items-center gap-2 text-sm text-gray-700 dark:text-gray-200">
            <input
              v-model="resetDaily"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              :disabled="submitting"
              data-test="bulk-reset-daily"
            />
            <span>{{ t('admin.subscriptions.daily') }}</span>
          </label>
          <label class="flex cursor-pointer items-center gap-2 text-sm text-gray-700 dark:text-gray-200">
            <input
              v-model="resetWeekly"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              :disabled="submitting"
              data-test="bulk-reset-weekly"
            />
            <span>{{ t('admin.subscriptions.weekly') }}</span>
          </label>
          <label class="flex cursor-pointer items-center gap-2 text-sm text-gray-700 dark:text-gray-200">
            <input
              v-model="resetMonthly"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              :disabled="submitting"
              data-test="bulk-reset-monthly"
            />
            <span>{{ t('admin.subscriptions.monthly') }}</span>
          </label>
        </div>
      </div>

      <!-- Revoke warning -->
      <div
        v-else-if="action === 'revoke'"
        class="rounded-lg border border-amber-200 bg-amber-50 p-3 text-sm text-amber-800 dark:border-amber-800/50 dark:bg-amber-900/20 dark:text-amber-300"
      >
        {{ t('admin.subscriptions.bulk.revokeWarning', { count: uniqueIds.length }) }}
      </div>

      <!-- Validation / API error -->
      <div
        v-if="errorMessage"
        class="rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-800/50 dark:bg-red-900/20 dark:text-red-300"
        data-test="bulk-subscription-error"
      >
        {{ errorMessage }}
      </div>

      <!-- Result summary -->
      <div
        v-if="result"
        class="space-y-2 rounded-lg border border-gray-200 bg-gray-50 p-3 dark:border-dark-700 dark:bg-dark-900/40"
        data-test="bulk-subscription-result"
      >
        <p class="text-sm font-medium text-gray-900 dark:text-white">
          {{
            t('admin.subscriptions.bulk.resultSummary', {
              success: result.success_count,
              failed: result.failed_count
            })
          }}
        </p>
        <ul
          v-if="failedItems.length > 0"
          class="max-h-40 space-y-1 overflow-y-auto text-xs text-red-600 dark:text-red-400"
          data-test="bulk-subscription-failed-list"
        >
          <li v-for="item in failedItems" :key="item.subscription_id">
            #{{ item.subscription_id }}: {{ item.error || t('admin.subscriptions.bulk.itemFailed') }}
          </li>
        </ul>
      </div>
    </div>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button
          type="button"
          class="btn btn-secondary"
          :disabled="submitting"
          data-test="bulk-subscription-cancel"
          @click="handleClose"
        >
          {{ result ? t('common.close') : t('common.cancel') }}
        </button>
        <button
          v-if="!result"
          type="button"
          class="btn"
          :class="action === 'revoke' ? 'btn-danger' : 'btn-primary'"
          :disabled="submitDisabled"
          data-test="bulk-subscription-submit"
          @click="handleSubmit"
        >
          {{ submitting ? t('admin.subscriptions.bulk.submitting') : submitLabel }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import {
  bulkAction,
  type SubscriptionBulkActionRequest,
  type SubscriptionBulkActionResult,
  type SubscriptionBulkActionType
} from '@/api/admin/subscriptions'
import {
  MAX_BULK_SUBSCRIPTION_ACTIONS,
  MAX_SUBSCRIPTION_ADJUST_DAYS,
  completeBulkSubscriptionOperation,
  prepareBulkSubscriptionOperation
} from './bulkSubscriptionOperation'

const props = defineProps<{
  show: boolean
  action: SubscriptionBulkActionType | null
  subscriptionIds: number[]
}>()

const emit = defineEmits<{
  close: []
  completed: [result: SubscriptionBulkActionResult]
}>()

const { t } = useI18n()

const extendDays = ref<number>(30)
const resetDaily = ref(true)
const resetWeekly = ref(true)
const resetMonthly = ref(true)
const submitting = ref(false)
const errorMessage = ref('')
const result = ref<SubscriptionBulkActionResult | null>(null)

const uniqueIds = computed(() =>
  [...new Set(props.subscriptionIds)].filter((id) => Number.isSafeInteger(id) && id > 0)
)
const exceedsLimit = computed(() => uniqueIds.value.length > MAX_BULK_SUBSCRIPTION_ACTIONS)

const dialogTitle = computed(() => {
  switch (props.action) {
    case 'extend':
      return t('admin.subscriptions.bulk.extendTitle')
    case 'reset_quota':
      return t('admin.subscriptions.bulk.resetQuotaTitle')
    case 'revoke':
      return t('admin.subscriptions.bulk.revokeTitle')
    default:
      return t('admin.subscriptions.bulk.title')
  }
})

const submitLabel = computed(() => {
  switch (props.action) {
    case 'extend':
      return t('admin.subscriptions.bulk.extendAction')
    case 'reset_quota':
      return t('admin.subscriptions.bulk.resetQuotaAction')
    case 'revoke':
      return t('admin.subscriptions.bulk.revokeAction')
    default:
      return t('common.confirm')
  }
})

const failedItems = computed(() => (result.value?.results ?? []).filter((item) => !item.success))

const validationError = computed(() => {
  if (!props.action || uniqueIds.value.length === 0) return ''
  if (exceedsLimit.value) {
    return t('admin.subscriptions.bulk.maxSelectionError', { max: MAX_BULK_SUBSCRIPTION_ACTIONS })
  }
  if (props.action === 'extend') {
    const days = Number(extendDays.value)
    if (
      !Number.isInteger(days) ||
      days === 0 ||
      days < -MAX_SUBSCRIPTION_ADJUST_DAYS ||
      days > MAX_SUBSCRIPTION_ADJUST_DAYS
    ) {
      return t('admin.subscriptions.bulk.invalidDays')
    }
  }
  if (props.action === 'reset_quota') {
    if (!resetDaily.value && !resetWeekly.value && !resetMonthly.value) {
      return t('admin.subscriptions.bulk.selectWindowRequired')
    }
  }
  return ''
})

const submitDisabled = computed(
  () => submitting.value || !props.action || uniqueIds.value.length === 0 || !!validationError.value
)

watch(
  () => [props.show, props.action] as const,
  ([show]) => {
    if (!show) return
    extendDays.value = 30
    resetDaily.value = true
    resetWeekly.value = true
    resetMonthly.value = true
    errorMessage.value = ''
    result.value = null
  }
)

function handleClose() {
  if (submitting.value) return
  emit('close')
}

async function handleSubmit() {
  if (!props.action || submitDisabled.value) {
    if (validationError.value) errorMessage.value = validationError.value
    return
  }

  const input: SubscriptionBulkActionRequest = {
    subscription_ids: uniqueIds.value,
    action: props.action
  }
  if (props.action === 'extend') {
    input.days = Number(extendDays.value)
  } else if (props.action === 'reset_quota') {
    input.daily = resetDaily.value
    input.weekly = resetWeekly.value
    input.monthly = resetMonthly.value
  }

  const operation = prepareBulkSubscriptionOperation(input)
  submitting.value = true
  errorMessage.value = ''

  try {
    const response = await bulkAction(operation.request, operation.key)
    completeBulkSubscriptionOperation(operation)
    result.value = response
    emit('completed', response)
  } catch (error: unknown) {
    const err = error as {
      status?: number
      code?: string | number
      reason?: string
      response?: { status?: number; data?: { code?: string | number; reason?: string; message?: string; detail?: string } }
      message?: string
    }
    const status = err.status ?? err.response?.status
    const marker = String(err.reason ?? err.code ?? err.response?.data?.reason ?? err.response?.data?.code ?? '')
    const isRetryableConflict = status === 409 && marker === 'IDEMPOTENCY_IN_PROGRESS'
    if (status && status >= 400 && status < 500 && !isRetryableConflict) {
      completeBulkSubscriptionOperation(operation)
    }
    errorMessage.value =
      err.response?.data?.message ||
      err.message ||
      err.response?.data?.detail ||
      t('admin.subscriptions.bulk.failed')
  } finally {
    submitting.value = false
  }
}
</script>
