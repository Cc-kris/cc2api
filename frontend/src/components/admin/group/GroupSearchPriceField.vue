<template>
  <div class="border-t pt-4">
    <label :for="id" class="input-label">{{ t(perCall ? 'admin.groups.searchPricing.perCallLabel' : 'admin.groups.searchPricing.label') }}</label>
    <p :id="`${id}-hint`" class="mb-2 text-xs text-gray-500 dark:text-gray-400">
      {{ t(perCall ? 'admin.groups.searchPricing.perCallHint' : 'admin.groups.searchPricing.hint') }}
    </p>
    <input
      :id="id"
      ref="input"
      v-model="price"
      :name="perCall ? 'web_search_price_per_call' : 'search_price_per_1k'"
      type="text"
      inputmode="decimal"
      autocomplete="off"
      class="input min-h-12 text-base"
      :class="{ 'border-red-500': invalid }"
      :aria-invalid="invalid"
      :aria-describedby="invalid ? `${id}-hint ${id}-error` : `${id}-hint`"
      @blur="validate()"
      @input="clearResolvedError"
    />
    <p aria-live="polite" class="text-sm text-red-600 dark:text-red-400">
      <span v-if="invalid" :id="`${id}-error`" class="mt-1 block">
        {{ t('admin.groups.searchPricing.invalid') }}
      </span>
    </p>
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { parseGroupSearchPrice } from './groupSearchPrice'

defineProps<{ id: string; perCall?: boolean }>()
const price = defineModel<string>({ required: true })
const { t } = useI18n()
const input = ref<HTMLInputElement>()
const invalid = ref(false)

function validate(focus = false) {
  const result = parseGroupSearchPrice(price.value)
  invalid.value = result === undefined
  if (invalid.value && focus) input.value?.focus()
  return result
}

function clearResolvedError(event: Event) {
  if (invalid.value && parseGroupSearchPrice((event.target as HTMLInputElement).value) !== undefined) {
    invalid.value = false
  }
}

defineExpose({ validate })
</script>
