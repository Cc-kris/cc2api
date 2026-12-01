<template>
  <div class="flex items-start gap-4">
    <!-- Preview Box -->
    <div class="flex-shrink-0">
      <div
        class="flex items-center justify-center overflow-hidden rounded-xl border-2 border-dashed border-gray-300 bg-gray-50 dark:border-dark-600 dark:bg-dark-800"
        :class="[previewSizeClass, { 'border-solid': !!modelValue }]"
      >
        <!-- SVG mode: render inline -->
        <span
          v-if="mode === 'svg' && modelValue"
          class="text-gray-600 dark:text-gray-300 [&>svg]:h-full [&>svg]:w-full"
          :class="innerSizeClass"
          v-html="sanitizedValue"
        ></span>
        <!-- Image mode: show as img -->
        <img
          v-else-if="mode === 'image' && modelValue"
          :src="modelValue"
          alt=""
          class="h-full w-full object-contain"
        />
        <!-- Empty placeholder -->
        <svg
          v-else
          class="text-gray-400 dark:text-dark-500"
          :class="placeholderSizeClass"
          fill="none"
          viewBox="0 0 24 24"
          stroke="currentColor"
        >
          <path
            stroke-linecap="round"
            stroke-linejoin="round"
            stroke-width="1.5"
            d="M4 16l4.586-4.586a2 2 0 012.828 0L16 16m-2-2l1.586-1.586a2 2 0 012.828 0L20 14m-6-6h.01M6 20h12a2 2 0 002-2V6a2 2 0 00-2-2H6a2 2 0 00-2 2v12a2 2 0 002 2z"
          />
        </svg>
      </div>
    </div>

    <LocalFilePicker
      class="flex-1"
      :accept="acceptTypes"
      :choose-label="uploadLabel || t('common.chooseImageFile')"
      :file-name="selection?.value === modelValue ? selection?.name : undefined"
      :hint="hint"
      :error="error"
      @select="handleUpload"
      @cancel="cancelRead"
    >
      <template #actions>
        <button
          v-if="modelValue"
          type="button"
          class="btn btn-secondary btn-sm min-h-11 text-red-600 hover:text-red-700 dark:text-red-400"
          @click="removeImage"
        >
          <Icon name="trash" size="sm" class="mr-1.5" :stroke-width="2" aria-hidden="true" />
          {{ removeLabel || t('common.removeFile') }}
        </button>
      </template>
    </LocalFilePicker>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import LocalFilePicker from '@/components/common/LocalFilePicker.vue'
import Icon from '@/components/icons/Icon.vue'
import { sanitizeSvg } from '@/utils/sanitize'

const { t } = useI18n()

const props = withDefaults(defineProps<{
  modelValue: string
  mode?: 'image' | 'svg'
  size?: 'sm' | 'md'
  uploadLabel?: string
  removeLabel?: string
  hint?: string
  maxSize?: number // bytes
}>(), {
  mode: 'image',
  size: 'md',
  hint: '',
  maxSize: 300 * 1024,
})

const emit = defineEmits<{
  'update:modelValue': [value: string]
}>()

const error = ref('')

const acceptTypes = computed(() => props.mode === 'svg' ? '.svg' : 'image/*')

const sanitizedValue = computed(() =>
  props.mode === 'svg' ? sanitizeSvg(props.modelValue ?? '') : ''
)

const previewSizeClass = computed(() => props.size === 'sm' ? 'h-14 w-14' : 'h-20 w-20')
const innerSizeClass = computed(() => props.size === 'sm' ? 'h-7 w-7' : 'h-12 w-12')
const placeholderSizeClass = computed(() => props.size === 'sm' ? 'h-5 w-5' : 'h-8 w-8')

const selection = ref<{ name: string; value: string }>()
let pendingRead: FileReader | undefined

function cancelRead() {
  const previous = pendingRead
  pendingRead = undefined
  previous?.abort()
  error.value = ''
}

function removeImage() {
  cancelRead()
  selection.value = undefined
  emit('update:modelValue', '')
}

watch(() => [props.mode, props.modelValue], () => {
  cancelRead()
  if (selection.value?.value !== props.modelValue) selection.value = undefined
})
onBeforeUnmount(cancelRead)

function handleUpload(file: File) {
  cancelRead()
  if (props.maxSize && file.size > props.maxSize) {
    error.value = t('common.uploadFileTooLarge', {
      size: (file.size / 1024).toFixed(1),
      max: (props.maxSize / 1024).toFixed(0),
    })
    return
  }

  const svg = props.mode === 'svg'
  if (!svg && !file.type.startsWith('image/')) {
    error.value = t('common.imageFileRequired')
    return
  }

  const reader = new FileReader()
  pendingRead = reader
  reader.onload = () => {
    if (pendingRead !== reader) return
    pendingRead = undefined
    if (typeof reader.result !== 'string') return
    const value = svg ? reader.result.trim() : reader.result
    if (!value) return
    selection.value = { name: file.name, value }
    emit('update:modelValue', value)
  }
  reader.onerror = () => {
    if (pendingRead !== reader) return
    pendingRead = undefined
    error.value = t('common.uploadFileReadFailed')
  }
  if (svg) reader.readAsText(file)
  else reader.readAsDataURL(file)
}
</script>
