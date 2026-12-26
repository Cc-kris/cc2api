<template>
  <fieldset class="space-y-3 rounded-lg bg-gray-50 p-4 dark:bg-dark-700/50">
    <legend class="input-label">{{ t('admin.accounts.cnQuota.title') }}</legend>
    <div v-if="platform !== 'deepseek'">
      <label :for="`${id}-mode`" class="input-label">{{ t('admin.accounts.cnQuota.accountMode') }}</label>
      <select :id="`${id}-mode`" v-model="model.accountMode" name="account_mode" class="input" :aria-describedby="`${id}-defaults`" @change="emit('mode-change', model.accountMode)">
        <option value="payg">{{ t('admin.accounts.cnQuota.payg') }}</option>
        <option value="coding">Coding Plan</option>
      </select>
    </div>
    <p :id="`${id}-defaults`" class="input-hint">{{ t('admin.accounts.cnQuota.defaultHint') }}</p>
    <p v-if="platform === 'kimi' && model.accountMode === 'coding'" class="input-hint">{{ t('admin.accounts.cnQuota.kimiHint') }}</p>
    <div v-for="field in urlFields" :key="field.key">
      <label :for="`${id}-${field.key}`" class="input-label">{{ t(`admin.accounts.cnQuota.${field.label}`) }}</label>
      <input :id="`${id}-${field.key}`" v-model="model[field.key]" :name="field.name" type="url" class="input" autocorrect="off" autocapitalize="none" :spellcheck="false" :aria-describedby="`${id}-defaults`" />
    </div>
    <template v-if="platform === 'zhipu' && model.accountMode === 'coding'">
      <div>
        <label :for="`${id}-organization`" class="input-label">{{ t('admin.accounts.cnQuota.organization') }}</label>
        <input :id="`${id}-organization`" v-model="model.organization" name="zhipu_organization" type="text" class="input" autocorrect="off" autocapitalize="none" :spellcheck="false" :aria-describedby="`${id}-team`" />
      </div>
      <div>
        <label :for="`${id}-project`" class="input-label">{{ t('admin.accounts.cnQuota.project') }}</label>
        <input :id="`${id}-project`" v-model="model.project" name="zhipu_project" type="text" class="input" autocorrect="off" autocapitalize="none" :spellcheck="false" :aria-describedby="`${id}-team`" />
      </div>
      <p :id="`${id}-team`" class="input-hint">{{ t('admin.accounts.cnQuota.teamHint') }}</p>
      <details class="text-sm text-gray-600 dark:text-gray-300">
        <summary class="cursor-pointer">{{ t('admin.accounts.cnQuota.teamHelpTitle') }}</summary>
        <p class="mt-2">{{ t('admin.accounts.cnQuota.teamHelp') }}</p>
      </details>
    </template>
  </fieldset>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { CNQuotaForm } from './cnQuotaCredentials'

defineProps<{ platform: string; id: string }>()
const model = defineModel<CNQuotaForm>({ required: true })
const emit = defineEmits<{ 'mode-change': [mode: 'payg' | 'coding'] }>()
const { t } = useI18n()
const urlFields = [
  { key: 'quotaUrl', name: 'quota_url', label: 'quotaUrl' },
  { key: 'balanceUrl', name: 'balance_url', label: 'balanceUrl' }
] as const
</script>
