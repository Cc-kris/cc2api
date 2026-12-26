<template>
  <div>
    <label :for="id" class="input-label">{{ t('admin.accounts.ollamaCloud.sessionLabel') }}</label>
    <input
      :id="id"
      v-model="session"
      name="ollama_cloud_session"
      type="password"
      class="input font-mono"
      autocomplete="new-password"
      autocapitalize="none"
      autocorrect="off"
      spellcheck="false"
      data-1p-ignore
      data-lpignore="true"
      data-bwignore="true"
      :aria-describedby="`${id}-hint`"
      :disabled="remove"
    />
    <p :id="`${id}-hint`" class="input-hint">
      {{ t('admin.accounts.ollamaCloud.sessionHint') }}
      <template v-if="configured">{{ t('admin.accounts.ollamaCloud.sessionConfigured') }}</template>
    </p>
    <label v-if="configured" class="mt-1 flex min-h-11 items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
      <input v-model="remove" type="checkbox" class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500" />
      {{ t('admin.accounts.ollamaCloud.sessionRemove') }}
    </label>
  </div>
</template>

<script setup lang="ts">
import { useId } from 'vue'
import { useI18n } from 'vue-i18n'

const id = useId()
const { t } = useI18n()
const session = defineModel<string>({ required: true })
const remove = defineModel<boolean>('remove', { default: false })
defineProps<{ configured?: boolean }>()
</script>
