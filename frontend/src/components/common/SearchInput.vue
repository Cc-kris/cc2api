<template>
  <div class="relative w-full">
    <div class="pointer-events-none absolute inset-y-0 left-0 flex items-center pl-3">
      <Icon name="search" size="md" class="text-gray-400" />
    </div>
    <input
      :value="modelValue"
      type="text"
      class="input pl-10"
      :placeholder="placeholder"
      @compositionstart="handleCompositionStart"
      @compositionend="handleCompositionEnd"
      @input="handleInput"
    />
  </div>
</template>

<script setup lang="ts">
import { onUnmounted, ref } from 'vue'
import Icon from '@/components/icons/Icon.vue'

const props = withDefaults(defineProps<{
  modelValue: string
  placeholder?: string
  debounceMs?: number
}>(), {
  placeholder: 'Search...',
  debounceMs: 300
})

const emit = defineEmits<{
  (e: 'update:modelValue', value: string): void
  (e: 'search', value: string): void
}>()

const isComposing = ref(false)
let searchTimer: ReturnType<typeof setTimeout> | null = null

const clearSearchTimer = () => {
  if (searchTimer !== null) {
    clearTimeout(searchTimer)
    searchTimer = null
  }
}

const scheduleSearch = (value: string) => {
  clearSearchTimer()
  searchTimer = setTimeout(() => {
    searchTimer = null
    if (isComposing.value) return
    emit('search', value)
  }, props.debounceMs)
}

const handleCompositionStart = () => {
  isComposing.value = true
  clearSearchTimer()
}

const handleCompositionEnd = (event: CompositionEvent) => {
  isComposing.value = false
  const value = (event.target as HTMLInputElement).value
  emit('update:modelValue', value)
  scheduleSearch(value)
}

const handleInput = (event: Event) => {
  if (isComposing.value) return
  const value = (event.target as HTMLInputElement).value
  emit('update:modelValue', value)
  scheduleSearch(value)
}

onUnmounted(clearSearchTimer)
</script>
