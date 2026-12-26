<template>
  <div class="space-y-4 rounded-lg border border-gray-200 p-4 dark:border-dark-600" data-testid="recharge-bonus-editor">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h4 class="text-sm font-semibold text-gray-900 dark:text-white">
          {{ t('admin.settings.payment.rechargeBonusTitle') }}
        </h4>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.settings.payment.rechargeBonusDesc') }}
        </p>
      </div>
      <!-- Mode switcher -->
      <div class="flex rounded-lg border border-gray-200 dark:border-dark-600" role="group">
        <button
          type="button"
          data-testid="bonus-mode-bonus"
          class="px-3 py-1.5 text-xs font-medium transition-colors first:rounded-l-lg"
          :class="mode === 'bonus'
            ? 'bg-primary-600 text-white'
            : 'text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700'"
          @click="setMode('bonus')"
        >
          {{ t('admin.settings.payment.rechargeBonusModeBonus') }}
        </button>
        <button
          type="button"
          data-testid="bonus-mode-discount"
          class="px-3 py-1.5 text-xs font-medium transition-colors last:rounded-r-lg"
          :class="mode === 'discount'
            ? 'bg-primary-600 text-white'
            : 'text-gray-600 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700'"
          @click="setMode('discount')"
        >
          {{ t('admin.settings.payment.rechargeBonusModeDiscount') }}
        </button>
      </div>
    </div>

    <p class="text-xs text-gray-500 dark:text-gray-400">
      {{ mode === 'discount'
        ? t('admin.settings.payment.rechargeBonusModeDiscountHint')
        : t('admin.settings.payment.rechargeBonusModeBonusHint') }}
    </p>

    <!-- Tiers list -->
    <div class="space-y-2">
      <div class="flex items-center justify-between gap-2">
        <span class="text-xs font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.settings.payment.rechargeBonusTiersLabel') }}
        </span>
        <div class="flex items-center gap-2">
          <button
            v-if="tiers.length > 1"
            type="button"
            class="btn btn-secondary btn-sm"
            data-testid="sort-tiers-btn"
            @click="sortTiers"
          >
            {{ t('admin.settings.payment.sortTiers') }}
          </button>
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            data-testid="add-tier-btn"
            :disabled="tiers.length >= MAX_TIERS"
            @click="addTier"
          >
            + {{ t('admin.settings.payment.addTier') }}
          </button>
        </div>
      </div>

      <p v-if="!tiers.length" class="rounded-lg bg-gray-50 px-3 py-2 text-xs text-gray-500 dark:bg-dark-800 dark:text-gray-400">
        {{ t('admin.settings.payment.noBonusTiers') }}
      </p>

      <div
        v-for="(tier, idx) in tiers"
        :key="idx"
        class="grid grid-cols-[1fr_1fr_auto] items-end gap-2 rounded-lg bg-gray-50 p-2.5 dark:bg-dark-800"
      >
        <div>
          <label class="mb-1 block text-[11px] font-medium text-gray-500 dark:text-gray-400">
            {{ t('admin.settings.payment.tierMinAmount') }}
          </label>
          <input
            :value="tier.min_amount"
            type="number"
            step="0.01"
            min="0"
            class="input text-sm"
            :data-testid="`tier-min-${idx}`"
            @input="updateTier(idx, 'min_amount', ($event.target as HTMLInputElement).value)"
          />
        </div>
        <div>
          <label class="mb-1 block text-[11px] font-medium text-gray-500 dark:text-gray-400">
            {{ mode === 'discount'
              ? t('admin.settings.payment.tierDiscountPercent')
              : t('admin.settings.payment.tierBonusPercent') }}
          </label>
          <div class="relative">
            <input
              :value="tier.bonus_percent"
              type="number"
              step="0.01"
              min="0"
              :max="mode === 'discount' ? 99.99 : 1000"
              class="input pr-7 text-sm"
              :data-testid="`tier-percent-${idx}`"
              @input="updateTier(idx, 'bonus_percent', ($event.target as HTMLInputElement).value)"
            />
            <span class="pointer-events-none absolute inset-y-0 right-0 flex items-center pr-2.5 text-xs text-gray-400">%</span>
          </div>
        </div>
        <button
          type="button"
          class="rounded-lg p-2 text-gray-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-900/20 dark:hover:text-red-400"
          :data-testid="`remove-tier-${idx}`"
          :title="t('common.delete')"
          @click="removeTier(idx)"
        >
          <svg class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M6 18L18 6M6 6l12 12" /></svg>
        </button>
      </div>

      <p v-if="validationError" class="text-xs font-medium text-red-600 dark:text-red-400" data-testid="bonus-validation-error">
        {{ validationError }}
      </p>
    </div>

    <!-- Notice textarea -->
    <div>
      <div class="flex items-center justify-between gap-2">
        <label class="input-label mb-1">
          {{ t('admin.settings.payment.rechargeBonusNotice') }}
        </label>
        <span class="text-[11px] text-gray-400">{{ notice.length }} / {{ MAX_NOTICE_LEN }}</span>
      </div>
      <textarea
        :value="notice"
        rows="3"
        class="input text-sm"
        data-testid="bonus-notice-input"
        :placeholder="t('admin.settings.payment.rechargeBonusNoticePlaceholder')"
        @input="emit('update:notice', ($event.target as HTMLTextAreaElement).value)"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { RechargeBonusMode, RechargeBonusTier } from '@/types/payment'

const MAX_TIERS = 20
const MAX_PERCENT = 1000
const MAX_NOTICE_LEN = 10000

const props = defineProps<{
  mode: RechargeBonusMode
  tiers: RechargeBonusTier[]
  notice: string
}>()

const emit = defineEmits<{
  'update:mode': [value: RechargeBonusMode]
  'update:tiers': [value: RechargeBonusTier[]]
  'update:notice': [value: string]
  'validation-change': [error: string]
}>()

const { t } = useI18n()

function hasMoreThanTwoDecimals(value: number): boolean {
  const scaled = value * 100
  return Math.abs(scaled - Math.round(scaled)) > 1e-6
}

const validationError = computed(() => {
  if (props.tiers.length > MAX_TIERS) {
    return t('admin.settings.payment.bonusTierTooMany', { max: MAX_TIERS })
  }
  const seen = new Set<string>()
  for (const tier of props.tiers) {
    const minAmount = Number(tier.min_amount)
    const percent = Number(tier.bonus_percent)
    if (!Number.isFinite(minAmount) || minAmount < 0 || hasMoreThanTwoDecimals(minAmount)) {
      return t('admin.settings.payment.bonusTierMinInvalid')
    }
    if (!Number.isFinite(percent) || percent < 0 || percent > MAX_PERCENT || hasMoreThanTwoDecimals(percent)) {
      return t('admin.settings.payment.bonusTierPercentInvalid', { max: MAX_PERCENT })
    }
    if (props.mode === 'discount' && percent >= 100) {
      return t('admin.settings.payment.bonusTierDiscountTooHigh')
    }
    const key = minAmount.toFixed(2)
    if (seen.has(key)) {
      return t('admin.settings.payment.bonusTierDuplicate', { min: key })
    }
    seen.add(key)
  }
  if (props.notice.length > MAX_NOTICE_LEN) {
    return t('admin.settings.payment.bonusNoticeTooLong', { max: MAX_NOTICE_LEN })
  }
  return ''
})

watch(validationError, (err) => {
  emit('validation-change', err)
}, { immediate: true })

function setMode(next: RechargeBonusMode) {
  emit('update:mode', next)
}

function addTier() {
  if (props.tiers.length >= MAX_TIERS) return
  const lastMin = props.tiers.length ? Math.max(...props.tiers.map((tier) => Number(tier.min_amount) || 0)) : 0
  const nextMin = lastMin > 0 ? lastMin + 100 : 100
  emit('update:tiers', [...props.tiers, { min_amount: nextMin, bonus_percent: 10 }])
}

function removeTier(index: number) {
  emit('update:tiers', props.tiers.filter((_, idx) => idx !== index))
}

function updateTier(index: number, field: keyof RechargeBonusTier, rawValue: string) {
  const num = rawValue === '' ? 0 : Number(rawValue)
  const next = props.tiers.map((tier, idx) =>
    idx === index ? { ...tier, [field]: Number.isNaN(num) ? 0 : num } : { ...tier },
  )
  emit('update:tiers', next)
}

function sortTiers() {
  const sorted = [...props.tiers].sort((a, b) => (Number(a.min_amount) || 0) - (Number(b.min_amount) || 0))
  emit('update:tiers', sorted)
}

defineExpose({
  validationError,
  sortTiers,
})
</script>
