<template>
  <div class="border-t pt-4">
    <label :for="id" class="input-label">{{ t('admin.groups.modelAllowlist.title') }}</label>
    <p class="mb-2 text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.groups.modelAllowlist.hint') }}
    </p>
    <textarea
      :id="id"
      :name="`${id}-model-allowlist`"
      :value="allowlistToText(value)"
      rows="3"
      autocomplete="off"
      spellcheck="false"
      class="input w-full font-mono"
      :placeholder="t('admin.groups.modelAllowlist.placeholder')"
      :aria-describedby="`${id}-model-allowlist-help`"
      @input="update($event)"
    />
    <p :id="`${id}-model-allowlist-help`" class="mt-1 text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.groups.modelAllowlist.example') }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { allowlistToText, textToAllowlist, type GroupModelAllowlist } from './groupModelAllowlist'

defineProps<{ id: string }>()
const value = defineModel<GroupModelAllowlist>({ required: true })
const { t } = useI18n()

function update(event: Event) {
  value.value = textToAllowlist((event.target as HTMLTextAreaElement).value)
}
</script>