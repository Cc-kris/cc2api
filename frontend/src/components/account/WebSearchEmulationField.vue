<template>
  <div class="space-y-2 border-t border-gray-200 pt-4 dark:border-dark-600">
    <label :for="id" class="input-label mb-0">{{ t('admin.accounts.anthropic.webSearchEmulation') }}</label>
    <p :id="`${id}-help`" class="text-xs text-gray-600 dark:text-gray-400">
      {{ t('admin.accounts.anthropic.webSearchEmulationDesc') }}
    </p>
    <select :id="id" v-model="mode" :aria-describedby="`${id}-help`" class="input w-full text-sm sm:w-56">
      <option value="default">{{ t('admin.accounts.anthropic.webSearchDefault') }}</option>
      <option value="enabled">{{ t('admin.accounts.anthropic.webSearchEnabled') }}</option>
      <option value="disabled">{{ t('admin.accounts.anthropic.webSearchDisabled') }}</option>
    </select>
  </div>
</template>

<script setup lang="ts">
import { useId } from 'vue'
import { useI18n } from 'vue-i18n'
import type { WebSearchEmulationMode } from '@/utils/accountWebSearchEmulation'

const id = useId()
const { t } = useI18n()
const mode = defineModel<WebSearchEmulationMode>({ required: true })
</script>
