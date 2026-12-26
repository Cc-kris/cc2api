<template>
  <div class="min-w-0">
    <div v-if="label" :id="labelId" class="input-label">{{ label }}</div>
    <div class="flex flex-wrap items-center gap-2">
      <button
        type="button"
        class="btn btn-secondary btn-sm min-h-11 max-w-full whitespace-normal"
        :disabled="disabled"
        :aria-labelledby="label ? `${labelId} ${buttonId}` : undefined"
        :aria-describedby="[statusId, hint ? hintId : null, error ? errorId : null].filter(Boolean).join(' ')"
        @click="input?.click()"
      >
        <span :id="buttonId">{{ chooseLabel || t('common.chooseFile') }}</span>
      </button>
      <slot name="actions" />
    </div>
    <input ref="input" type="file" hidden :accept="accept" :multiple="multiple" :disabled="disabled" @change="onChange" @cancel="emit('cancel')" />
    <p :id="statusId" class="mt-1 break-all text-xs text-gray-600 dark:text-gray-300" role="status">
      {{ fileName ? t('common.selectedFile', { name: fileName }) : t('common.noFileSelected') }}
    </p>
    <p v-if="hint" :id="hintId" class="mt-1 text-xs text-gray-600 dark:text-gray-300">{{ hint }}</p>
    <p :id="errorId" class="text-xs text-red-600 dark:text-red-400" role="alert">{{ error }}</p>
  </div>
</template>

<script setup lang="ts">
import { ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'

const { t } = useI18n()
const props = defineProps<{
  multiple?: boolean
  accept: string
  fileName?: string
  label?: string
  chooseLabel?: string
  hint?: string
  error?: string
  disabled?: boolean
}>()
const emit = defineEmits<{ select: [file: File]; selectFiles: [files: File[]]; cancel: [] }>()
const input = ref<HTMLInputElement | null>(null)
const id = useId()
const labelId = `${id}-label`
const buttonId = `${id}-button`
const statusId = `${id}-status`
const hintId = `${id}-hint`
const errorId = `${id}-error`

function onChange(event: Event) {
  const target = event.target as HTMLInputElement
  if (props.disabled) return
  const files = Array.from(target.files || [])
  // Keep the actual selection in application state, so choosing the same file fires change again.
  target.value = ''
  if (!files.length) emit('cancel')
  else if (props.multiple) emit('selectFiles', files)
  else emit('select', files[0]!)
}
</script>
