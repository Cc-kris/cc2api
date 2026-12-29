<template>
  <div class="space-y-4">
    <!-- Quick Amount Buttons -->
    <div v-if="quickAmountItems.length > 0">
      <label class="mb-2 block text-sm font-medium text-gray-700 dark:text-gray-300">
        {{ t('payment.quickAmounts') }}
      </label>
      <div class="grid grid-cols-2 gap-2 sm:grid-cols-3">
        <button
          v-for="item in quickAmountItems"
          :key="item.amount"
          type="button"
          :class="[
            'flex min-w-0 flex-col items-center justify-center rounded-lg border-2 px-3 py-2.5 text-center transition-colors',
            modelValue === item.amount
              ? 'border-primary-500 bg-primary-50 text-primary-700 dark:border-primary-400 dark:bg-primary-900/40 dark:text-primary-300'
              : 'border-gray-200 bg-white text-gray-700 hover:border-gray-300 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-200 dark:hover:border-dark-500',
          ]"
          @click="selectAmount(item.amount)"
        >
          <span class="flex max-w-full flex-wrap items-center justify-center gap-1 leading-tight">
            <span class="text-base font-semibold tabular-nums">{{ formatAmountLabel(item.amount) }}</span>
            <span
              v-if="item.badge"
              :class="[
                'rounded px-1.5 py-0.5 text-[10px] font-semibold leading-none whitespace-nowrap',
                item.mode === 'discount'
                  ? 'bg-emerald-100 text-emerald-700 dark:bg-emerald-900/40 dark:text-emerald-300'
                  : 'bg-amber-100 text-amber-700 dark:bg-amber-900/40 dark:text-amber-300',
              ]"
            >
              {{ item.badge }}
            </span>
          </span>
          <span
            v-if="item.subLabel"
            class="mt-1 text-[11px] leading-tight text-gray-500 dark:text-dark-400 tabular-nums"
          >
            {{ item.subLabel }}
          </span>
        </button>
      </div>
    </div>
    <p
      v-else-if="!allowCustom"
      class="rounded-lg border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-700 dark:border-amber-800/60 dark:bg-amber-950/30 dark:text-amber-300"
      data-testid="no-available-quick-amounts"
    >
      {{ t('payment.noAvailableQuickAmounts') }}
    </p>

    <!-- Custom Amount Input -->
    <div v-if="allowCustom">
      <label for="payment-custom-amount" class="mb-1.5 block text-sm font-medium text-gray-700 dark:text-gray-300">
        {{ t('payment.customAmount') }}
      </label>
      <div class="relative">
        <input
          id="payment-custom-amount"
          ref="inputRef"
          :value="customText"
          type="text"
          :inputmode="maxFractionDigits === 0 ? 'numeric' : 'decimal'"
          autocomplete="off"
          class="input w-full pr-14 text-base tabular-nums"
          :placeholder="customPlaceholder"
          @input="onCustomInput"
          @blur="onCustomBlur"
        />
        <span
          v-if="currency"
          class="pointer-events-none absolute inset-y-0 right-3 flex items-center text-xs font-medium text-gray-400 dark:text-dark-400"
        >
          {{ currency }}
        </span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatPaymentAmount } from './currency'
import {
  currencyMaxFractionDigits,
  formatBonusPercent,
  quoteRechargeBonus,
  type RechargeBonusMode,
  type RechargeBonusTier,
} from '@/utils/rechargeBonus'

const props = withDefaults(defineProps<{
  amounts?: number[]
  modelValue: number | null
  min?: number
  max?: number
  currency?: string
  multiplier?: number
  bonusTiers?: RechargeBonusTier[]
  bonusMode?: RechargeBonusMode
  allowCustom?: boolean
}>(), {
  amounts: () => [10, 50, 100, 500],
  min: 0,
  max: 0,
  currency: 'CNY',
  multiplier: 1,
  bonusTiers: () => [],
  bonusMode: 'bonus',
  allowCustom: false,
})

const emit = defineEmits<{
  'update:modelValue': [value: number | null]
}>()

const { t, locale } = useI18n()
const inputRef = ref<HTMLInputElement | null>(null)
const customText = ref(props.modelValue != null && props.modelValue > 0 ? String(props.modelValue) : '')

const maxFractionDigits = computed(() => currencyMaxFractionDigits(props.currency))

const validInputPattern = computed(() => {
  if (maxFractionDigits.value === 0) return /^\d+$/
  return new RegExp(`^\\d+(?:\\.\\d{0,${maxFractionDigits.value}})?$`)
})

// 0 = no limit
const filteredAmounts = computed(() =>
  props.amounts.filter((a) => (props.min <= 0 || a >= props.min) && (props.max <= 0 || a <= props.max))
)

const localeCode = computed(() => {
  const raw = locale as unknown
  if (typeof raw === 'string') return raw
  if (raw && typeof raw === 'object' && 'value' in raw) {
    return String((raw as { value?: string }).value || '')
  }
  return undefined
})

const customPlaceholder = computed(() => {
  if (props.min > 0 && props.max > 0) {
    return t('payment.customAmountRangePlaceholder', { min: props.min, max: props.max })
  }
  if (props.min > 0) {
    return t('payment.customAmountMinPlaceholder', { min: props.min })
  }
  return t('payment.customAmountPlaceholder')
})

function formatAmountLabel(amt: number): string {
  return props.currency ? formatPaymentAmount(amt, props.currency, localeCode.value) : String(amt)
}

const quickAmountItems = computed(() =>
  filteredAmounts.value.map((amt) => {
    const quote = quoteRechargeBonus({
      paymentAmount: amt,
      multiplier: props.multiplier,
      tiers: props.bonusTiers,
      mode: props.bonusMode,
      currency: props.currency,
    })
    let badge = ''
    let subLabel = ''
    if (quote.percent > 0) {
      const pctText = formatBonusPercent(quote.percent)
      if (quote.mode === 'discount') {
        badge = t('payment.bonus.discountBadge', { percent: pctText })
        subLabel = t('payment.bonus.payAfterDiscount', {
          amount: formatAmountLabel(quote.payBase),
        })
      } else {
        badge = t('payment.bonus.bonusBadge', { percent: pctText })
        subLabel = t('payment.bonus.creditedTotal', {
          amount: `$${quote.credited.toFixed(2)}`,
        })
      }
    }
    return {
      amount: amt,
      badge,
      subLabel,
      mode: quote.mode,
    }
  }),
)

watch(() => props.modelValue, (next) => {
  if (next == null || next <= 0) {
    if (customText.value !== '') {
      const parsed = Number(customText.value)
      if (!Number.isNaN(parsed) && parsed > 0) {
        customText.value = ''
      }
    }
    return
  }
  const currentParsed = customText.value === '' ? null : Number(customText.value)
  if (currentParsed !== next) {
    customText.value = String(next)
  }
})

function selectAmount(amt: number) {
  customText.value = String(amt)
  if (inputRef.value) {
    inputRef.value.value = customText.value
  }
  emit('update:modelValue', amt)
}

function onCustomInput(event: Event) {
  const target = event.target as HTMLInputElement
  const raw = target.value

  if (raw === '') {
    customText.value = ''
    emit('update:modelValue', null)
    return
  }

  // Reject invalid format and immediately roll back DOM input value (V10-T47 / R46)
  if (!validInputPattern.value.test(raw)) {
    target.value = customText.value
    return
  }

  customText.value = raw
  if (raw.endsWith('.')) {
    // Allow intermediate typing state like "10." without rejecting or overwriting
    return
  }

  const parsed = Number(raw)
  if (!Number.isFinite(parsed) || parsed <= 0) {
    emit('update:modelValue', null)
    return
  }
  emit('update:modelValue', parsed)
}

function onCustomBlur() {
  if (customText.value.endsWith('.')) {
    const trimmed = customText.value.replace(/\.+$/, '')
    customText.value = trimmed
    if (inputRef.value) {
      inputRef.value.value = trimmed
    }
    const parsed = Number(trimmed)
    emit('update:modelValue', Number.isFinite(parsed) && parsed > 0 ? parsed : null)
  }
}
</script>
