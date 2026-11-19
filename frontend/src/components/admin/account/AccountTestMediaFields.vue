<template>
  <div v-if="isMedia" class="min-w-0 space-y-3">
    <LocalFilePicker
      :accept="imageTypes.join(',')"
      :label="t(mode === 'video' ? 'admin.accounts.accountTestMedia.firstFrameLabel' : 'admin.accounts.accountTestMedia.imageLabel')"
      :choose-label="t('common.chooseImageFile')"
      :file-name="image?.name"
      :hint="t('admin.accounts.accountTestMedia.imageHint')"
      :error="imageError"
      :disabled="disabled"
      @select="selectImage"
      @cancel="clearImage"
    >
      <template #actions>
        <button v-if="image || pendingRead || imageError" type="button" class="btn btn-secondary btn-sm min-h-11" :disabled="disabled" @click="clearImage">
          {{ t('common.removeFile') }}
        </button>
      </template>
    </LocalFilePicker>
    <img v-if="image" :src="image.dataURL" :alt="t('admin.accounts.accountTestMedia.imagePreview')" class="max-h-40 w-full rounded-lg object-contain" />
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import LocalFilePicker from '@/components/common/LocalFilePicker.vue'

const props = defineProps<{ mode: 'image' | 'video' | 'other'; disabled?: boolean }>()
const { t } = useI18n()
const imageTypes = ['image/png', 'image/jpeg', 'image/webp', 'image/gif']
const maxImageBytes = 4 * 1024 * 1024
const isMedia = computed(() => props.mode === 'image' || props.mode === 'video')
const image = ref<{ name: string; dataURL: string }>()
const imageError = ref('')
const pendingRead = shallowRef<FileReader>()
type AccountTestMediaPayload = { image_data_url?: string }

function clearImage() {
  const previous = pendingRead.value
  pendingRead.value = undefined
  previous?.abort()
  image.value = undefined
  imageError.value = ''
}

function selectImage(file: File) {
  clearImage()
  if (!imageTypes.includes(file.type)) {
    imageError.value = t('admin.accounts.accountTestMedia.imageInvalid')
    return
  }
  if (file.size > maxImageBytes) {
    imageError.value = t('common.uploadFileTooLarge', {
      size: (file.size / 1024).toFixed(1), max: maxImageBytes / 1024,
    })
    return
  }
  const reader = new FileReader()
  pendingRead.value = reader
  reader.onload = () => {
    if (pendingRead.value !== reader) return
    pendingRead.value = undefined
    if (typeof reader.result === 'string') {
      image.value = { name: file.name, dataURL: reader.result }
      imageError.value = ''
    }
  }
  reader.onerror = () => {
    if (pendingRead.value !== reader) return
    pendingRead.value = undefined
    imageError.value = t('common.uploadFileReadFailed')
  }
  reader.readAsDataURL(file)
}

watch(() => props.mode, clearImage)
onBeforeUnmount(clearImage)

// The account test modal calls collect before dispatch and reset on account/dialog changes.
// T21 validates actual file content and never takes arbitrary destination URLs from this UI.
function collect(): AccountTestMediaPayload | null {
  if (!isMedia.value) return {}
  if (pendingRead.value) imageError.value = t('admin.accounts.accountTestMedia.imageReading')
  if (imageError.value) return null
  return image.value ? { image_data_url: image.value.dataURL } : {}
}

defineExpose({ collect, reset: clearImage })
</script>
