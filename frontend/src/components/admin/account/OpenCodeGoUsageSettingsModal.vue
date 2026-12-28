<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.opencodeGo.settingsTitle')"
    width="normal"
    @close="handleClose"
  >
    <div v-if="loading" class="py-8 text-center text-sm text-gray-500">
      {{ t('common.loading') }}
    </div>
    <div v-else-if="loadError" class="space-y-3 py-6 text-center" role="alert" data-testid="opencode-go-settings-load-error">
      <p class="text-sm text-red-600 dark:text-red-400">{{ loadError }}</p>
      <button type="button" class="btn btn-secondary btn-sm" data-testid="opencode-go-settings-retry" @click="loadSettings">
        {{ t('common.retry') }}
      </button>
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
        <button type="button" class="btn btn-secondary" :disabled="saving" @click="handleClose">
          {{ t('common.cancel') }}
        </button>
        <button
          type="submit"
          form="opencode-go-usage-settings-form"
          data-testid="opencode-go-settings-save"
          class="btn btn-primary"
          :disabled="loading || saving || !loadedSuccessfully"
        >
          {{ saving ? t('common.submitting') : t('common.save') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { onBeforeUnmount, reactive, ref, watch } from 'vue'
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
const loadedSuccessfully = ref(false)
const loadError = ref('')
const validationError = ref('')
const form = reactive<OpenCodeGoUsageSettings>({ ...OPENCODE_GO_USAGE_DEFAULTS })

let sessionSeq = 0
let loadController: AbortController | null = null

const cancelActiveLoad = () => {
  loadController?.abort()
  loadController = null
}

onBeforeUnmount(() => {
  sessionSeq++
  cancelActiveLoad()
})

const handleClose = () => {
  if (saving.value) return
  sessionSeq++
  cancelActiveLoad()
  emit('close')
}

const loadSettings = async () => {
  cancelActiveLoad()
  const currentSession = ++sessionSeq
  const controller = new AbortController()
  loadController = controller
  loading.value = true
  loadedSuccessfully.value = false
  loadError.value = ''
  validationError.value = ''
  try {
    const settings = await adminAPI.accounts.getOpenCodeGoUsageSettings(controller.signal)
    if (currentSession !== sessionSeq || controller.signal.aborted || !props.show) return
    form.enabled = Boolean(settings.enabled)
    form.interval_minutes = settings.interval_minutes
    form.debounce_minutes = settings.debounce_minutes
    loadedSuccessfully.value = true
  } catch (err) {
    if (currentSession !== sessionSeq || controller.signal.aborted || !props.show) return
    const msg = extractApiErrorMessage(err, t('admin.accounts.opencodeGo.settingsLoadFailed'))
    loadError.value = msg
    appStore.showError(msg)
  } finally {
    if (currentSession === sessionSeq) {
      loading.value = false
      loadController = null
    }
  }
}

watch(
  () => props.show,
  (show) => {
    if (show) {
      void loadSettings()
    } else {
      sessionSeq++
      cancelActiveLoad()
      loading.value = false
      saving.value = false
    }
  },
  { immediate: true },
)

const handleSave = async () => {
  if (saving.value || !loadedSuccessfully.value) return
  validationError.value = ''
  const errorKey = validateOpenCodeGoUsageSettings(form)
  if (errorKey) {
    validationError.value = t(`admin.accounts.opencodeGo.${errorKey}`)
    return
  }
  const currentSession = sessionSeq
  saving.value = true
  try {
    const saved = await adminAPI.accounts.updateOpenCodeGoUsageSettings({
      enabled: form.enabled,
      interval_minutes: form.interval_minutes,
      debounce_minutes: form.debounce_minutes,
    })
    if (currentSession !== sessionSeq) return
    form.enabled = Boolean(saved.enabled)
    form.interval_minutes = saved.interval_minutes
    form.debounce_minutes = saved.debounce_minutes
    appStore.showSuccess(t('admin.accounts.opencodeGo.settingsSaved'))
    emit('saved', saved)
    emit('close')
  } catch (err) {
    if (currentSession !== sessionSeq) return
    validationError.value = extractApiErrorMessage(err, t('admin.accounts.opencodeGo.settingsSaveFailed'))
  } finally {
    if (currentSession === sessionSeq) {
      saving.value = false
    }
  }
}
</script>
