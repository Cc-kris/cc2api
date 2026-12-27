<template>
  <BaseDialog
    :show="show"
    :title="t('keys.bulkEdit.title')"
    width="normal"
    :close-on-escape="!submitting"
    :show-close-button="!submitting"
    @close="close"
  >
    <form id="bulk-edit-keys-form" class="space-y-5" @submit.prevent="submit">
      <div class="space-y-1 text-sm">
        <p class="font-medium text-gray-900 dark:text-white">
          {{ t('keys.bulkEdit.selectedCount', { count: pendingKeys.length }) }}
        </p>
        <p class="text-gray-500 dark:text-gray-400">{{ t('keys.bulkEdit.hint') }}</p>
      </div>

      <fieldset :disabled="submitting" class="space-y-5">
        <div class="space-y-2">
          <label class="flex items-center gap-2 text-sm font-medium text-gray-700 dark:text-gray-300">
            <input
              v-model="enabled.group_id"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              data-test="enable-group"
            />
            {{ t('keys.groupLabel') }}
          </label>
          <Select
            v-if="enabled.group_id"
            v-model="groupId"
            :options="groupOptions"
            :placeholder="t('keys.selectGroup')"
            :disabled="submitting"
            :aria-label="t('keys.groupLabel')"
            searchable
            data-test="group-input"
          />
        </div>

        <div class="space-y-2">
          <label class="flex items-center gap-2 text-sm font-medium text-gray-700 dark:text-gray-300">
            <input
              v-model="enabled.status"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              data-test="enable-status"
            />
            {{ t('keys.statusLabel') }}
          </label>
          <Select
            v-if="enabled.status"
            v-model="status"
            :options="statusOptions"
            :disabled="submitting"
            :aria-label="t('keys.statusLabel')"
            data-test="status-input"
          />
        </div>

        <div v-for="field in limitFields" :key="field.key" class="space-y-2">
          <label class="flex items-center gap-2 text-sm font-medium text-gray-700 dark:text-gray-300">
            <input
              v-model="enabled[field.key]"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              :data-test="`enable-${field.key}`"
            />
            {{ t(field.label) }}
          </label>
          <div v-if="enabled[field.key]">
            <input
              v-model="limits[field.key]"
              type="number"
              min="0"
              step="any"
              required
              class="input"
              :aria-label="t(field.label)"
              :data-test="`${field.key}-input`"
            />
            <p class="input-hint">{{ t('keys.bulkEdit.limitHint') }}</p>
          </div>
        </div>

        <div class="space-y-2">
          <label class="flex items-center gap-2 text-sm font-medium text-gray-700 dark:text-gray-300">
            <input
              v-model="enabled.expires_at"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              data-test="enable-expiration"
            />
            {{ t('keys.expiration') }}
          </label>
          <div v-if="enabled.expires_at" class="space-y-2">
            <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
              <input
                v-model="neverExpires"
                type="checkbox"
                class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
                data-test="never-expires"
              />
              {{ t('keys.noExpiration') }}
            </label>
            <input
              v-if="!neverExpires"
              v-model="expirationDate"
              type="datetime-local"
              required
              class="input"
              :aria-label="t('keys.expirationDate')"
              data-test="expiration-input"
            />
          </div>
        </div>

        <div v-for="field in ipFields" :key="field.key" class="space-y-2">
          <label class="flex items-center gap-2 text-sm font-medium text-gray-700 dark:text-gray-300">
            <input
              v-model="enabled[field.key]"
              type="checkbox"
              class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
              :data-test="`enable-${field.key}`"
            />
            {{ t(field.label) }}
          </label>
          <div v-if="enabled[field.key]">
            <textarea
              v-model="ipLists[field.key]"
              rows="3"
              class="input font-mono text-sm"
              :aria-label="t(field.label)"
              :data-test="`${field.key}-input`"
            />
            <p class="input-hint">{{ t('keys.bulkEdit.ipHint') }}</p>
          </div>
        </div>
      </fieldset>

      <p v-if="validationError" class="text-sm text-red-600 dark:text-red-400" role="alert">
        {{ validationError }}
      </p>

      <div
        v-if="failures.length"
        class="space-y-2 rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-700 dark:border-red-900/50 dark:bg-red-900/20 dark:text-red-300"
        data-test="bulk-edit-failures"
        role="alert"
      >
        <p>{{ t('keys.bulkEdit.failureHint') }}</p>
        <ul class="max-h-32 list-disc space-y-1 overflow-y-auto pl-5">
          <li v-for="failure in failures" :key="failure.id">
            {{ failure.name || `#${failure.id}` }}: {{ failure.message }}
          </li>
        </ul>
      </div>
    </form>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button type="button" class="btn btn-secondary" :disabled="submitting" @click="close">
          {{ t('common.cancel') }}
        </button>
        <button
          type="submit"
          form="bulk-edit-keys-form"
          class="btn btn-primary"
          :disabled="!canSubmit"
          data-test="bulk-edit-submit"
        >
          {{ submitting ? t('keys.saving') : t('keys.bulkEdit.apply', { count: pendingKeys.length }) }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import { keysAPI } from '@/api'
import { useAppStore } from '@/stores/app'
import type { ApiKey, Group, UpdateApiKeyRequest } from '@/types'

interface Props {
  show: boolean
  selectedKeys: ApiKey[]
  groups: Group[]
}

const props = defineProps<Props>()
const emit = defineEmits<{
  close: []
  updated: [succeededIds: number[]]
}>()

const { t } = useI18n()
const appStore = useAppStore()

const limitFields = [
  { key: 'quota', label: 'keys.quotaAmount' },
  { key: 'rate_limit_5h', label: 'keys.rateLimit5h' },
  { key: 'rate_limit_1d', label: 'keys.rateLimit1d' },
  { key: 'rate_limit_7d', label: 'keys.rateLimit7d' }
] as const

const ipFields = [
  { key: 'ip_whitelist', label: 'keys.ipWhitelist' },
  { key: 'ip_blacklist', label: 'keys.ipBlacklist' }
] as const

const submitting = ref(false)
const pendingKeys = ref<ApiKey[]>([])
const failures = ref<Array<{ id: number; name: string; message: string }>>([])

const enabled = reactive({
  group_id: false,
  status: false,
  quota: false,
  rate_limit_5h: false,
  rate_limit_1d: false,
  rate_limit_7d: false,
  expires_at: false,
  ip_whitelist: false,
  ip_blacklist: false
})

const groupId = ref<number | null>(null)
const status = ref<'active' | 'inactive'>('active')
const limits = reactive<Record<(typeof limitFields)[number]['key'], string>>({
  quota: '',
  rate_limit_5h: '',
  rate_limit_1d: '',
  rate_limit_7d: ''
})
const neverExpires = ref(false)
const expirationDate = ref('')
const ipLists = reactive<Record<(typeof ipFields)[number]['key'], string>>({
  ip_whitelist: '',
  ip_blacklist: ''
})

const groupOptions = computed(() =>
  props.groups.map((group) => ({ value: group.id, label: group.name }))
)

const statusOptions = computed(() => [
  { value: 'active', label: t('common.active') },
  { value: 'inactive', label: t('common.inactive') }
])

const hasSelectedField = computed(() => Object.values(enabled).some(Boolean))

const validationError = computed(() => {
  if (enabled.group_id && groupId.value === null) {
    return t('keys.groupRequired')
  }
  for (const { key } of limitFields) {
    if (!enabled[key]) continue
    const raw = String(limits[key]).trim()
    const num = Number(raw)
    if (!raw || !Number.isFinite(num) || num < 0) {
      return t('keys.bulkEdit.invalidLimit')
    }
  }
  if (enabled.expires_at && !neverExpires.value) {
    if (!expirationDate.value || Number.isNaN(new Date(expirationDate.value).getTime())) {
      return t('keys.bulkEdit.invalidExpiration')
    }
  }
  return ''
})

const canSubmit = computed(
  () => !submitting.value && pendingKeys.value.length > 0 && hasSelectedField.value && !validationError.value
)

watch(
  () => props.show,
  (show) => {
    if (!show) return
    pendingKeys.value = [...props.selectedKeys]
    failures.value = []
    ;(Object.keys(enabled) as Array<keyof typeof enabled>).forEach((key) => {
      enabled[key] = false
    })
    for (const { key } of limitFields) limits[key] = ''
    for (const { key } of ipFields) ipLists[key] = ''
    groupId.value = null
    status.value = 'active'
    neverExpires.value = false
    expirationDate.value = ''
  },
  { immediate: true }
)

const close = () => {
  if (!submitting.value) emit('close')
}

const errorMessage = (error: unknown): string => {
  const axiosDetail = (error as { response?: { data?: { message?: unknown; detail?: unknown } } } | null)
    ?.response?.data
  if (typeof axiosDetail?.message === 'string' && axiosDetail.message) return axiosDetail.message
  if (typeof axiosDetail?.detail === 'string' && axiosDetail.detail) return axiosDetail.detail
  const message = (error as { message?: unknown } | null)?.message
  return typeof message === 'string' && message ? message : t('keys.failedToSave')
}

const submit = async () => {
  if (!canSubmit.value) return
  const updates: UpdateApiKeyRequest = {}
  if (enabled.group_id) updates.group_id = groupId.value
  if (enabled.status) updates.status = status.value
  for (const { key } of limitFields) {
    if (enabled[key]) updates[key] = Number(limits[key])
  }
  for (const { key } of ipFields) {
    if (enabled[key]) {
      updates[key] = ipLists[key]
        .split('\n')
        .map((ip) => ip.trim())
        .filter(Boolean)
    }
  }
  if (enabled.expires_at) {
    updates.expires_at = neverExpires.value ? '' : new Date(expirationDate.value).toISOString()
  }

  submitting.value = true
  try {
    const result = await keysAPI.bulkUpdate(
      pendingKeys.value.map((key) => key.id),
      updates
    )
    failures.value = result.failures.map(({ id, error }) => ({
      id,
      name: pendingKeys.value.find((key) => key.id === id)?.name ?? '',
      message: errorMessage(error)
    }))
    const failedIds = new Set(result.failures.map(({ id }) => id))
    pendingKeys.value = pendingKeys.value.filter((key) => failedIds.has(key.id))
    if (result.succeededIds.length) emit('updated', result.succeededIds)
    if (result.failures.length) {
      appStore.showError(
        t('keys.bulkEdit.partialFailure', {
          success: result.succeededIds.length,
          failed: result.failures.length
        })
      )
    } else {
      appStore.showSuccess(t('keys.bulkEdit.success', { count: result.succeededIds.length }))
      emit('close')
    }
  } catch (error) {
    appStore.showError(errorMessage(error))
  } finally {
    submitting.value = false
  }
}
</script>
