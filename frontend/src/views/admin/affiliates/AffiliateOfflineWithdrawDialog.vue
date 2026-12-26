<template>
  <BaseDialog
    :show="show"
    :title="t('admin.affiliates.offlineWithdraw.title')"
    width="normal"
    @close="handleClose"
  >
    <form id="offline-withdraw-form" class="space-y-4" @submit.prevent="handleSubmit">
      <div class="rounded-lg border border-gray-100 bg-gray-50 p-3 text-sm dark:border-dark-700 dark:bg-dark-800">
        <div class="font-mono text-gray-900 dark:text-white">#{{ userId }}</div>
        <div v-if="userEmail" class="mt-0.5 font-medium text-gray-900 dark:text-white">{{ userEmail }}</div>
        <div v-if="username" class="text-xs text-gray-500 dark:text-dark-400">{{ username }}</div>
        <div v-if="availableQuota != null" class="mt-2 flex items-center justify-between border-t border-gray-200 pt-2 text-xs dark:border-dark-600">
          <span class="text-gray-500 dark:text-gray-400">{{ t('admin.affiliates.overview.availableQuota') }}</span>
          <span class="font-semibold text-gray-900 dark:text-white">${{ availableQuota.toFixed(2) }}</span>
        </div>
      </div>

      <div>
        <label class="input-label">
          {{ t('admin.affiliates.offlineWithdraw.amountLabel') }}
          <span class="text-red-500">*</span>
        </label>
        <div class="relative">
          <span class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-gray-500">$</span>
          <input
            v-model="amountInput"
            type="number"
            step="0.00000001"
            min="0.00000001"
            class="input pl-7"
            data-testid="offline-withdraw-amount"
            :disabled="submitting || retryLocked"
            required
          />
        </div>
        <p v-if="retryLocked" class="mt-1 text-xs text-amber-600 dark:text-amber-400" data-testid="offline-withdraw-retry-locked">
          {{ t('admin.affiliates.offlineWithdraw.retryLockedHint') }}
        </p>
        <p v-else class="mt-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.affiliates.offlineWithdraw.amountHint') }}
        </p>
      </div>

      <div class="rounded-lg bg-gray-50 px-3 py-2 text-[11px] text-gray-500 dark:bg-dark-800 dark:text-gray-400">
        <span class="font-medium">Idempotency-Key:</span>
        <span class="ml-1 break-all font-mono" data-testid="offline-withdraw-idempotency-key">{{ idempotencyKey }}</span>
      </div>

      <div
        v-if="errorMessage"
        class="rounded-lg border border-red-200 bg-red-50 p-3 text-xs text-red-700 dark:border-red-800/60 dark:bg-red-900/20 dark:text-red-300"
        role="alert"
        data-testid="offline-withdraw-error"
      >
        {{ errorMessage }}
      </div>

      <div
        v-if="replayedMessage"
        class="rounded-lg border border-blue-200 bg-blue-50 p-3 text-xs text-blue-700 dark:border-blue-800/60 dark:bg-blue-900/20 dark:text-blue-300"
        data-testid="offline-withdraw-replayed"
      >
        {{ replayedMessage }}
      </div>
    </form>

    <template #footer>
      <div class="flex flex-wrap items-center justify-between gap-2">
        <button
          v-if="retryLocked || conflictDetected"
          type="button"
          class="btn btn-secondary btn-sm"
          data-testid="offline-withdraw-reset-key"
          @click="resetAttempt"
        >
          {{ t('admin.affiliates.offlineWithdraw.resetKey') }}
        </button>
        <div v-else></div>
        <div class="flex justify-end gap-3">
          <button type="button" class="btn btn-secondary" :disabled="submitting" @click="handleClose">
            {{ t('common.cancel') }}
          </button>
          <button
            type="submit"
            form="offline-withdraw-form"
            class="btn btn-primary"
            data-testid="offline-withdraw-submit"
            :disabled="submitting"
          >
            {{ submitting
              ? t('common.submitting')
              : retryLocked
                ? t('admin.affiliates.offlineWithdraw.retrySubmit')
                : t('admin.affiliates.offlineWithdraw.submit') }}
          </button>
        </div>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { affiliatesAPI, type AffiliateWithdrawResult } from '@/api/admin/affiliates'
import { useAppStore } from '@/stores/app'

const props = defineProps<{
  show: boolean
  userId: number
  userEmail?: string
  username?: string
  availableQuota?: number | null
}>()

const emit = defineEmits<{
  close: []
  success: [result: AffiliateWithdrawResult]
}>()

const { t } = useI18n()
const appStore = useAppStore()

const amountInput = ref('')
const idempotencyKey = ref('')
const submitting = ref(false)
const retryLocked = ref(false)
const conflictDetected = ref(false)
const errorMessage = ref('')
const replayedMessage = ref('')

function generateIdempotencyKey(): string {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    return crypto.randomUUID()
  }
  return `aff-wd-${Date.now()}-${Math.random().toString(36).slice(2, 12)}`
}

function resetAttempt() {
  idempotencyKey.value = generateIdempotencyKey()
  retryLocked.value = false
  conflictDetected.value = false
  errorMessage.value = ''
  replayedMessage.value = ''
}

watch(() => [props.show, props.userId] as const, ([visible]) => {
  if (!visible) return
  amountInput.value = ''
  resetAttempt()
}, { immediate: true })

function extractErrorCode(err: unknown): { code: string; status: number; message: string } {
  const e = err as {
    response?: { status?: number; data?: { code?: string; reason?: string; message?: string; error?: string } }
    status?: number
    code?: string
    reason?: string
    message?: string
  }
  const status = e?.response?.status ?? e?.status ?? 0
  const data = e?.response?.data
  const code = String(data?.reason || data?.code || e?.reason || e?.code || '').trim().toUpperCase()
  const message = String(data?.message || data?.error || e?.message || '')
  return { code, status, message }
}

function handleClose() {
  if (submitting.value) return
  emit('close')
}

async function handleSubmit() {
  const parsed = Number(amountInput.value)
  if (!Number.isFinite(parsed) || parsed <= 0) {
    errorMessage.value = t('admin.affiliates.offlineWithdraw.invalidAmount')
    return
  }
  if (!idempotencyKey.value) {
    idempotencyKey.value = generateIdempotencyKey()
  }

  submitting.value = true
  errorMessage.value = ''
  replayedMessage.value = ''

  try {
    const result = await affiliatesAPI.offlineWithdraw(props.userId, parsed, idempotencyKey.value)
    retryLocked.value = false
    conflictDetected.value = false
    if (result.replayed) {
      const msg = t('admin.affiliates.offlineWithdraw.replayedSuccess')
      replayedMessage.value = msg
      appStore.showSuccess(msg)
    } else {
      appStore.showSuccess(t('admin.affiliates.offlineWithdraw.success'))
    }
    emit('success', result)
    emit('close')
  } catch (err: unknown) {
    const { code, status, message } = extractErrorCode(err)
    if (code === 'IDEMPOTENCY_KEY_CONFLICT' || status === 409) {
      conflictDetected.value = true
      retryLocked.value = false
      errorMessage.value = t('admin.affiliates.offlineWithdraw.keyConflict')
    } else if (code === 'AFFILIATE_QUOTA_INSUFFICIENT') {
      retryLocked.value = false
      idempotencyKey.value = generateIdempotencyKey()
      errorMessage.value = t('admin.affiliates.offlineWithdraw.quotaInsufficient')
    } else if (status >= 400 && status < 500) {
      retryLocked.value = false
      idempotencyKey.value = generateIdempotencyKey()
      errorMessage.value = message || t('common.error')
    } else {
      // Network/timeout or 5xx error: keep parameters locked and reuse the same Idempotency-Key.
      retryLocked.value = true
      errorMessage.value = message || t('admin.affiliates.offlineWithdraw.retryableError')
    }
  } finally {
    submitting.value = false
  }
}
</script>
