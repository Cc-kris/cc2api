<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.dataImportTitle')"
    width="normal"
    close-on-click-outside
    @close="handleClose"
  >
    <form id="import-data-form" class="space-y-4" @submit.prevent="handleImport">
      <div class="text-sm text-gray-600 dark:text-dark-300">
        {{ t('admin.accounts.dataImportHint') }}
      </div>
      <div
        class="rounded-lg border border-amber-200 bg-amber-50 p-3 text-xs text-amber-600 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-400"
      >
        {{ t('admin.accounts.dataImportWarning') }}
      </div>

      <div
        class="rounded-lg border border-dashed p-3"
        :class="dragDepth > 0
          ? 'border-primary-400 bg-primary-50 dark:border-primary-500 dark:bg-primary-900/20'
          : 'border-gray-300 bg-gray-50 dark:border-dark-600 dark:bg-dark-800'"
        data-testid="account-import-dropzone"
        @dragenter.prevent="handleDragEnter"
        @dragover.prevent
        @dragleave.prevent="handleDragLeave"
        @drop.prevent="handleDrop"
      >
        <LocalFilePicker
          accept="application/json,.json"
          multiple
          :label="t('admin.accounts.dataImportFile')"
          :file-name="files.map(file => file.name).join(', ')"
          :error="fileError"
          :disabled="importing"
          :hint="t('admin.accounts.import.dropHint')"
          @select-files="setFiles"
          @cancel="setFiles([])"
        />
      </div>

      <div
        v-if="result"
        class="space-y-2 rounded-xl border border-gray-200 p-4 dark:border-dark-700"
      >
        <div class="text-sm font-medium text-gray-900 dark:text-white">
          {{ t('admin.accounts.dataImportResult') }}
        </div>
        <div class="text-sm text-gray-700 dark:text-dark-300">
          {{ t('admin.accounts.dataImportResultSummary', result) }}
        </div>

        <div v-if="errorItems.length" class="mt-2">
          <div class="text-sm font-medium text-red-600 dark:text-red-400">
            {{ t('admin.accounts.dataImportErrors') }}
          </div>
          <div
            class="mt-2 max-h-48 overflow-auto rounded-lg bg-gray-50 p-3 font-mono text-xs dark:bg-dark-800"
          >
            <div v-for="(item, idx) in errorItems" :key="idx" class="whitespace-pre-wrap">
              {{ item.kind }} {{ item.name || item.proxy_key || '-' }} — {{ item.message }}
            </div>
          </div>
        </div>
      </div>
    </form>

    <template #footer>
      <div class="flex justify-end gap-3">
        <button class="btn btn-secondary" type="button" :disabled="importing" @click="handleClose">
          {{ t('common.cancel') }}
        </button>
        <button
          class="btn btn-primary"
          type="submit"
          form="import-data-form"
          :disabled="importing"
        >
          {{ importing ? t('admin.accounts.dataImporting') : t('admin.accounts.dataImportButton') }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import LocalFilePicker from '@/components/common/LocalFilePicker.vue'
import { adminAPI } from '@/api/admin'
import { useAppStore } from '@/stores/app'
import type { AdminDataImportResult, AdminDataPayload } from '@/types'

interface Props {
  show: boolean
}

interface Emits {
  (e: 'close'): void
  (e: 'imported'): void
}

const props = defineProps<Props>()
const emit = defineEmits<Emits>()

const { t } = useI18n()
const appStore = useAppStore()

const MAX_IMPORT_BYTES = 20 * 1024 * 1024

const importing = ref(false)
const files = ref<File[]>([])
const dragDepth = ref(0)
const result = ref<AdminDataImportResult | null>(null)

const fileError = ref('')
const errorItems = computed(() => result.value?.errors || [])

watch(() => props.show, () => {
  setFiles([])
  dragDepth.value = 0
})

function setFiles(next: File[]) {
  if (importing.value) return
  files.value = next.filter(file => /\.json$/i.test(file.name) || file.type === 'application/json')
  result.value = null
  fileError.value = next.length && !files.value.length ? t('admin.accounts.dataImportSelectFile') : ''
}

function handleDragEnter() {
  if (!importing.value) dragDepth.value += 1
}

function handleDragLeave() {
  dragDepth.value = Math.max(0, dragDepth.value - 1)
}

function handleDrop(event: DragEvent) {
  dragDepth.value = 0
  setFiles(Array.from(event.dataTransfer?.files || []))
}

function mergeDataPayloads(payloads: AdminDataPayload[]): AdminDataPayload {
  if (payloads.length === 1) return payloads[0]!
  return {
    type: payloads.find(item => typeof item.type === 'string')?.type,
    version: payloads.find(item => typeof item.version === 'number')?.version,
    exported_at: new Date().toISOString(),
    accounts: payloads.flatMap(item => item.accounts || []),
    proxies: payloads.flatMap(item => item.proxies || []),
    skipped_shadows: payloads.reduce((sum, item) => {
      const count = Number(item.skipped_shadows || 0)
      return Number.isFinite(count) ? sum + count : sum
    }, 0)
  }
}

// Reject malformed envelopes before merging, so an invalid file cannot silently
// disappear from a multi-file import. Individual account/proxy validation stays server-side.
function parseDataPayload(text: string): AdminDataPayload {
  const payload = JSON.parse(text)
  if (!payload || typeof payload !== 'object' || Array.isArray(payload)
    || !Array.isArray(payload.accounts)
    || !Array.isArray(payload.proxies)) {
    throw new SyntaxError('Invalid import envelope')
  }
  return payload
}

const handleClose = () => {
  if (importing.value) return
  emit('close')
}

const readFileAsText = async (sourceFile: File): Promise<string> => {
  if (typeof sourceFile.text === 'function') {
    return sourceFile.text()
  }

  if (typeof sourceFile.arrayBuffer === 'function') {
    const buffer = await sourceFile.arrayBuffer()
    return new TextDecoder().decode(buffer)
  }

  return await new Promise<string>((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(String(reader.result ?? ''))
    reader.onerror = () => reject(reader.error || new Error('Failed to read file'))
    reader.readAsText(sourceFile)
  })
}

const handleImport = async () => {
  if (importing.value) return
  if (!files.value.length) {
    fileError.value = t('admin.accounts.dataImportSelectFile')
    return
  }

  const selected = files.value
  if (selected.reduce((total, file) => total + file.size, 0) > MAX_IMPORT_BYTES) {
    fileError.value = t('admin.accounts.dataImportFileTooLarge', { max: '20 MiB' })
    return
  }

  importing.value = true
  fileError.value = ''
  try {
    const payloads: AdminDataPayload[] = []
    for (const sourceFile of selected) {
      const payload = parseDataPayload(await readFileAsText(sourceFile))
      const { type, version } = payload
      if ((type != null && type !== '' && type !== 'sub2api-data' && type !== 'sub2api-bundle')
        || (version != null && version !== 0 && version !== 1)) {
        fileError.value = t('admin.accounts.dataImportInvalidFile', { name: sourceFile.name })
        return
      }
      payloads.push(payload)
    }
    const dataPayload = mergeDataPayloads(payloads)

    const res = await adminAPI.accounts.importData({
      data: dataPayload,
      skip_default_group_bind: true
    })

    result.value = res

    const msgParams: Record<string, unknown> = {
      account_created: res.account_created,
      account_failed: res.account_failed,
      proxy_created: res.proxy_created,
      proxy_reused: res.proxy_reused,
      proxy_failed: res.proxy_failed,
    }
    if (res.account_failed > 0 || res.proxy_failed > 0) {
      appStore.showError(t('admin.accounts.dataImportCompletedWithErrors', msgParams))
    } else {
      appStore.showSuccess(t('admin.accounts.dataImportSuccess', msgParams))
      emit('imported')
    }
  } catch (error: any) {
    if (error instanceof SyntaxError) {
      fileError.value = t('admin.accounts.dataImportParseFailed')
    } else {
      appStore.showError(error?.message || t('admin.accounts.dataImportFailed'))
    }
  } finally {
    importing.value = false
  }
}
</script>
