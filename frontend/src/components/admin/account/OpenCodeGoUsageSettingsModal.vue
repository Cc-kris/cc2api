<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.opencodeGo.settingsTitle')"
    width="normal"
    @close="$emit('close')"
  >
    <div v-if="loading" class="py-8 text-center text-sm text-gray-500">
      {{ t('common.loading') }}
    </div>
    <form v-else id="opencode-go-usage-settings-form" class="space-y-4" @submit.prevent="handleSave">
      <p class="text-sm text-gray-600 dark:text-gray-400">
        {{ t('admin.accounts.opencodeGo.settingsDescription') }}
      </p>

      <div class="flex items-center justify-between rounded-lg border border-gray-200 p-3 dark:border-dark-700">
        <div>
          <label for="opencode-go-settings-enabled" class="text-sm font-medium text-gray-900 dark:text-white">
            {{ t('admin.accounts.opencodeGo.settingsEnabled') }}
          </label>
          <p class="text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.accounts.opencodeGo.settingsEnabledHint') }}
          </p>
        </div>
        <input
          id="opencode-go-settings-enabled"
          v-model="form.enabled"
          data-testid="opencode-go-settings-enabled"
          type="checkbox"
          class="h-4 w-4 rounded border-gray-300 text-pink-600 focus:ring-pink-500"
        />
      </div>

      <div>
        <label for="opencode-go-settings-debounce" class="input-label">
          {{ t('admin.accounts.opencodeGo.debounceMinutes') }}
        </label>
        <input
          id="opencode-go-settings-debounce"
          v-model.number="form.debounce_minutes"
          data-testid="opencode-go-settings-debounce"
          type="number"
          min="1"
          max="60"
          step="1"
          class="input"
        />
        <p class="input-hint">{{ t('admin.accounts.opencodeGo.debounceMinutesHint') }}</p>
      </div>

      <div>
        <label for="opencode-go-settings-interval" class="input-label">
          {{ t('admin.accounts.opencodeGo.intervalMinutes') }}
        </label>
        <input
          id="opencode-go-settings-interval"
          v-model.number="form.interval_minutes"
          data-testid="opencode-go-settings-interval"
          type="number"
          min="5"
          max="1440"
          step="1"
          class="input"
        />
        <p class="input-hint">{{ t('admin.accounts.opencodeGo.intervalMinutesHint') }}</p>
      </div>

      <p v-if="validationError" role="alert" data-testid="opencode-go-settings-error" class="text-sm text-red-600 dark:text-red-400">
        {{ validationError }}
      </p>
    </form>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button type="button" class="btn btn-secondary" @click="$emit('close')">
          {{ t('common.cancel') }}
        </button>
        <button
          type="submit"
          form="opencode-go-usage-settings-form"
          data-testid="opencode-go-settings-save"
          class="btn btn-primary"
          :disabled="loading || saving"
        >
          {{ saving ? t('common.submitting') : t('common.save') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import { useAppStore } from '@/stores/app'
import type { OpenCodeGoUsageSettings } from '@/types'
import { extractApiErrorMessage } from '@/utils/apiError'
import { OPENCODE_GO_USAGE_DEFAULTS, validateOpenCodeGoUsageSettings } from '@/utils/opencodeGoUsage'
import BaseDialog from '@/components/common/BaseDialog.vue'

const props = defineProps<{ show: boolean }>()
const emit = defineEmits<{
  (e: 'close'): void
  (e: 'saved', settings: OpenCodeGoUsageSettings): void
}>()

const { t } = useI18n()
const appStore = useAppStore()
const loading = ref(false)
const saving = ref(false)
const validationError = ref('')
const form = reactive<OpenCodeGoUsageSettings>({ ...OPENCODE_GO_USAGE_DEFAULTS })

const loadSettings = async () => {
  loading.value = true
  validationError.value = ''
  try {
    const settings = await adminAPI.accounts.getOpenCodeGoUsageSettings()
    form.enabled = Boolean(settings.enabled)
    form.interval_minutes = settings.interval_minutes
    form.debounce_minutes = settings.debounce_minutes
  } catch (err) {
    appStore.showError(extractApiErrorMessage(err, t('admin.accounts.opencodeGo.settingsLoadFailed')))
  } finally {
    loading.value = false
  }
}

watch(
  () => props.show,
  (show) => {
    if (show) {
      void loadSettings()
    }
  },
  { immediate: true },
)

const handleSave = async () => {
  if (saving.value) return
  validationError.value = ''
  const errorKey = validateOpenCodeGoUsageSettings(form)
  if (errorKey) {
    validationError.value = t(`admin.accounts.opencodeGo.${errorKey}`)
    return
  }
  saving.value = true
  try {
    const saved = await adminAPI.accounts.updateOpenCodeGoUsageSettings({
      enabled: form.enabled,
      interval_minutes: form.interval_minutes,
      debounce_minutes: form.debounce_minutes,
    })
    form.enabled = Boolean(saved.enabled)
    form.interval_minutes = saved.interval_minutes
    form.debounce_minutes = saved.debounce_minutes
    appStore.showSuccess(t('admin.accounts.opencodeGo.settingsSaved'))
    emit('saved', saved)
    emit('close')
  } catch (err) {
    validationError.value = extractApiErrorMessage(err, t('admin.accounts.opencodeGo.settingsSaveFailed'))
  } finally {
    saving.value = false
  }
}
</script>
