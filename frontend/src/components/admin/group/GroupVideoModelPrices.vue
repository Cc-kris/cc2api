<template>
  <fieldset class="mt-4 min-w-0 space-y-3">
    <legend class="input-label">{{ t('admin.groups.videoPricing.modelPricesTitle') }}</legend>
    <p :id="`${id}-hint`" class="text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.groups.videoPricing.modelPricesHint') }}
    </p>
    <fieldset v-for="(values, family, index) in draft" :key="family" class="min-w-0 rounded-lg border border-gray-200 p-3 dark:border-dark-600">
      <legend class="max-w-full break-all px-1 text-sm font-medium">{{ family }}</legend>
      <div class="grid gap-3 sm:grid-cols-3">
        <div v-for="tier in videoPriceResolutions" :key="tier" class="min-w-0">
          <label :for="fieldId(index, tier)" class="input-label">{{ tier }} (USD/s)</label>
          <input
            :id="fieldId(index, tier)"
            v-model="values[tier]"
            :name="`video_model_prices[${family}][${tier}]`"
            :data-model-family="family"
            :data-resolution="tier"
            type="text"
            inputmode="decimal"
            autocomplete="off"
            class="input min-h-12 text-base"
            :class="{ 'border-red-500': errors.has(fieldId(index, tier)) }"
            :aria-invalid="errors.has(fieldId(index, tier))"
            :aria-describedby="errors.has(fieldId(index, tier)) ? `${id}-hint ${fieldId(index, tier)}-error` : `${id}-hint`"
            @blur="check(fieldId(index, tier), values[tier])"
            @input="clearResolvedError(fieldId(index, tier), $event)"
          />
          <p v-if="errors.has(fieldId(index, tier))" :id="`${fieldId(index, tier)}-error`" class="mt-1 text-sm text-red-600 dark:text-red-400">
            {{ t('admin.groups.videoPricing.modelPriceInvalid') }}
          </p>
        </div>
      </div>
    </fieldset>
    <p class="sr-only" aria-live="polite">{{ errors.size > 0 ? t('admin.groups.videoPricing.modelPriceInvalid') : '' }}</p>
  </fieldset>
</template>

<script setup lang="ts">
import { nextTick, reactive, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { parseVideoModelPrice, videoModelPricePayload, videoPriceResolutions, type VideoModelPriceDraft, type VideoPriceResolution } from './groupVideoModelPrices'

const props = defineProps<{ id: string }>()
const draft = defineModel<VideoModelPriceDraft>({ required: true })
const { t } = useI18n()
const errors = reactive(new Set<string>())
const fieldId = (index: number, tier: VideoPriceResolution) => `${props.id}-${index}-${tier}`

watch(draft, () => errors.clear())

function check(id: string, raw: string) {
  if (parseVideoModelPrice(raw) === undefined) {
    errors.add(id)
    return false
  }
  errors.delete(id)
  return true
}

function clearResolvedError(id: string, event: Event) {
  if (errors.has(id) && parseVideoModelPrice((event.target as HTMLInputElement).value) !== undefined) {
    errors.delete(id)
  }
}

function validate() {
  let firstInvalid = ''
  Object.values(draft.value).forEach((values, index) => {
    for (const tier of videoPriceResolutions) {
      const id = fieldId(index, tier)
      if (!check(id, values[tier]) && !firstInvalid) firstInvalid = id
    }
  })
  if (firstInvalid) {
    void nextTick(() => document.getElementById(firstInvalid)?.focus())
    return undefined
  }
  return videoModelPricePayload(draft.value)
}

defineExpose({ validate })
</script>
