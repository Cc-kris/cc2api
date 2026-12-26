<template>
  <div class="flex flex-wrap items-start gap-2 rounded border p-2"
       :class="isEmpty ? 'border-red-400 bg-red-50 dark:border-red-500 dark:bg-red-950/20' : 'border-gray-200 bg-white dark:border-dark-500 dark:bg-dark-700'">
    <!-- Token mode: context range + prices ($/MTok) -->
    <template v-if="mode === 'token'">
      <div class="w-20">
        <label class="text-xs text-gray-400">Min</label>
        <input :value="interval.min_tokens" @input="updateNumber('min_tokens', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" min="0" class="input mt-0.5 text-xs" />
      </div>
      <div class="w-20">
        <label class="text-xs text-gray-400">Max <span class="text-gray-300">(含)</span></label>
        <input :value="interval.max_tokens ?? ''" @input="updateNumber('max_tokens', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" min="0" class="input mt-0.5 text-xs" :placeholder="'∞'" />
      </div>
      <div class="flex-1">
        <label class="text-xs text-gray-400">{{ t('admin.channels.form.inputPrice', '输入') }} <span v-if="isEmpty" class="text-red-500">*</span> <span class="text-gray-300">$/M</span></label>
        <input :value="interval.input_price" @input="updateNumber('input_price', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" step="any" min="0" class="input mt-0.5 text-xs" />
      </div>
      <div class="flex-1">
        <label class="text-xs text-gray-400">{{ t('admin.channels.form.outputPrice', '输出') }} <span v-if="isEmpty" class="text-red-500">*</span> <span class="text-gray-300">$/M</span></label>
        <input :value="interval.output_price" @input="updateNumber('output_price', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" step="any" min="0" class="input mt-0.5 text-xs" />
      </div>
      <div class="flex-1">
        <label class="text-xs text-gray-400">{{ t('admin.channels.form.cacheWritePrice', '缓存W') }} <span class="text-gray-300">$/M</span></label>
        <input :value="interval.cache_write_price" @input="updateNumber('cache_write_price', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" step="any" min="0" class="input mt-0.5 text-xs" />
      </div>
      <div class="flex-1">
        <label class="text-xs text-gray-400" :title="t('admin.channels.form.cacheWrite1hPriceHint')">{{ t('admin.channels.form.cacheWrite1hPriceShort') }} <span class="text-gray-300">$/M</span></label>
        <input :value="interval.cache_write_1h_price" @input="updateNumber('cache_write_1h_price', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" step="any" min="0" class="input mt-0.5 text-xs" />
      </div>
      <div class="flex-1">
        <label class="text-xs text-gray-400">{{ t('admin.channels.form.cacheReadPrice', '缓存R') }} <span class="text-gray-300">$/M</span></label>
        <input :value="interval.cache_read_price" @input="updateNumber('cache_read_price', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" step="any" min="0" class="input mt-0.5 text-xs" />
      </div>
    </template>

    <!-- Per-request / Image mode: tier label + context range + price -->
    <template v-else>
      <div class="w-24">
        <label class="text-xs text-gray-400">
          {{ mode === 'image' ? t('admin.channels.form.resolution', '分辨率') : t('admin.channels.form.tierLabel', '层级') }}
        </label>
        <input :value="interval.tier_label" @input="emitField('tier_label', ($event.target as HTMLInputElement).value)"
          type="text" class="input mt-0.5 text-xs" :placeholder="mode === 'image' ? '1K / 2K / 4K' : ''" />
      </div>
      <div class="w-20">
        <label class="text-xs text-gray-400">Min</label>
        <input :value="interval.min_tokens" @input="updateNumber('min_tokens', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" min="0" class="input mt-0.5 text-xs" />
      </div>
      <div class="w-20">
        <label class="text-xs text-gray-400">Max <span class="text-gray-300">(含)</span></label>
        <input :value="interval.max_tokens ?? ''" @input="updateNumber('max_tokens', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" min="0" class="input mt-0.5 text-xs" :placeholder="'∞'" />
      </div>
      <div class="flex-1">
        <label class="text-xs text-gray-400">
          {{ mode === 'per_second' ? t('admin.channels.form.perSecondPrice', '每秒价格') : t('admin.channels.form.perRequestPrice', '单次价格') }}
          <span v-if="isEmpty" class="text-red-500">*</span>
          <span class="text-gray-300">$</span>
        </label>
        <input :value="interval.per_request_price" @input="updateNumber('per_request_price', $event)"
          type="number" @beforeinput="preventInvalidNumberInput($event)" step="any" min="0" class="input mt-0.5 text-xs" />
      </div>
    </template>

    <fieldset v-if="mode === 'token'" class="order-last grid w-full grid-cols-2 gap-2 sm:grid-cols-4">
      <legend class="mb-1 text-xs text-gray-500">{{ t('admin.channels.timePricing.intervalHint') }}</legend>
      <label v-for="field in multiplierFields" :key="field.key" class="text-xs text-gray-500 dark:text-gray-400">
        {{ t(`admin.channels.timePricing.${field.label}`) }}
        <input :name="field.key" :value="interval[field.key] ?? ''" type="number" @beforeinput="preventInvalidNumberInput($event)" inputmode="decimal"
          min="0.000001" max="999999.999999" step="0.000001" class="input mt-0.5 text-sm"
          @input="updateNumber(field.key, $event)" />
      </label>
    </fieldset>
    <button type="button" :aria-label="t('common.delete')" @click="emit('remove')" class="mt-4 rounded p-0.5 text-gray-400 hover:text-red-500">
      <Icon name="x" size="sm" />
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import type { IntervalFormEntry } from './types'
import type { BillingMode } from '@/api/admin/channels'

const { t } = useI18n()

const props = defineProps<{
  interval: IntervalFormEntry
  mode: BillingMode
}>()

const emit = defineEmits<{
  update: [interval: IntervalFormEntry]
  remove: []
}>()

const multiplierFields = [
  { key: 'input_multiplier', label: 'inputMultiplier' },
  { key: 'output_multiplier', label: 'outputMultiplier' },
  { key: 'cache_write_multiplier', label: 'cacheWriteMultiplier' },
  { key: 'cache_read_multiplier', label: 'cacheReadMultiplier' },
] as const

// 检测所有价格字段是否都为空
const isEmpty = computed(() => {
  const iv = props.interval
  return multiplierFields.every(({ key }) => iv[key] == null || iv[key] === '') &&
    (iv.input_price == null || iv.input_price === '') &&
    (iv.output_price == null || iv.output_price === '') &&
    (iv.cache_write_price == null || iv.cache_write_price === '') &&
    (iv.cache_write_1h_price == null || iv.cache_write_1h_price === '') &&
    (iv.cache_read_price == null || iv.cache_read_price === '') &&
    (iv.per_request_price == null || iv.per_request_price === '')
})

function emitField(field: keyof IntervalFormEntry, value: string | number | null) {
  emit('update', { ...props.interval, [field]: value === '' ? null : value })
}

function parseTokenBound(val: string): number | null | undefined {
  const trimmed = val.trim()
  if (trimmed === '') return null
  const n = Number(trimmed)
  if (!Number.isFinite(n)) return undefined
  const truncated = Math.trunc(n)
  return Object.is(truncated, -0) ? 0 : truncated
}

function preventInvalidNumberInput(event: Event) {
  const data = (event as InputEvent).data
  // Number inputs otherwise clear a selected prior value when alphabetic input is rejected.
  if (data != null && /[^0-9.eE+-]/.test(data)) event.preventDefault()
}

function updateNumber(field: keyof IntervalFormEntry, event: Event) {
  const input = event.target as HTMLInputElement
  // Native number inputs also report '' for incomplete or overflowing numbers.
  if (input.validity.badInput) return
  if (field === 'min_tokens' || field === 'max_tokens') {
    const parsed = parseTokenBound(input.value)
    if (parsed === undefined) return
    emitField(field, field === 'min_tokens' ? parsed ?? 0 : parsed)
  } else if (Number.isFinite(Number(input.value))) {
    emitField(field, input.value)
  }
}
</script>
