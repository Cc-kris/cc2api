<template>
  <div class="space-y-4">
    <div class="card p-4">
      <div class="flex flex-wrap items-end gap-4">
        <div class="w-full sm:w-auto sm:min-w-[180px]">
          <label class="input-label">{{ t('usage.errors.category') }}</label>
          <Select v-model="localFilters.error_category" :options="categoryOptions" @change="applyFilters" />
        </div>

        <div class="w-full sm:w-auto sm:min-w-[160px]">
          <label class="input-label">{{ t('usage.errors.statusCode') }}</label>
          <input
            v-model="statusCodeInput"
            data-testid="user-errors-status-input"
            type="number"
            min="100"
            max="599"
            class="input"
            :placeholder="t('usage.errors.statusCodePlaceholder')"
            @keyup.enter="applyFilters"
            @blur="applyFilters"
          />
        </div>

        <div class="w-full sm:w-auto sm:min-w-[180px]">
          <label class="input-label">{{ t('usage.model') }}</label>
          <input
            v-model="modelInput"
            data-testid="user-errors-model-input"
            type="text"
            class="input"
            :placeholder="t('usage.errors.modelPlaceholder')"
            @keyup.enter="applyFilters"
            @blur="applyFilters"
          />
        </div>

        <div class="ml-auto flex items-center gap-2">
          <div ref="columnDropdownRef" class="relative">
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              @click="showColumnDropdown = !showColumnDropdown"
            >
              {{ t('usage.errors.columnSettings') }}
            </button>
            <div
              v-if="showColumnDropdown"
              class="absolute right-0 top-full z-50 mt-1 w-48 rounded-lg border border-gray-200 bg-white py-1 shadow-lg dark:border-dark-600 dark:bg-dark-800"
            >
              <button
                v-for="col in toggleableColumns"
                :key="col.key"
                type="button"
                class="flex w-full items-center justify-between px-4 py-2 text-left text-sm text-gray-700 hover:bg-gray-100 dark:text-gray-300 dark:hover:bg-dark-700"
                @click="toggleColumn(col.key)"
              >
                <span>{{ col.label }}</span>
                <span v-if="!hiddenColumns.has(col.key)" class="text-primary-600 dark:text-primary-400">✓</span>
              </button>
            </div>
          </div>
          <button type="button" class="btn btn-secondary btn-sm" :disabled="loading" @click="loadErrors">
            {{ t('common.refresh') }}
          </button>
          <button type="button" class="btn btn-secondary btn-sm" @click="resetFilters">
            {{ t('common.reset') }}
          </button>
        </div>
      </div>
    </div>

    <div v-if="disabledMessage" role="alert" data-testid="user-errors-disabled" class="card p-6 text-center text-sm text-amber-700 dark:text-amber-300">
      {{ disabledMessage }}
    </div>

    <div v-else class="card overflow-hidden">
      <DataTable
        :columns="visibleColumns"
        :data="rows"
        :loading="loading"
        :server-side-sort="true"
        default-sort-key="created_at"
        default-sort-order="desc"
        @sort="handleSort"
      >
        <template #cell-created_at="{ value }">
          <span class="text-sm text-gray-600 dark:text-gray-400">{{ formatDateTime(value) }}</span>
        </template>

        <template #cell-model="{ row }">
          <span class="font-medium text-gray-900 dark:text-white">{{ row.model || '-' }}</span>
        </template>

        <template #cell-api_key_name="{ row }">
          <span class="text-sm text-gray-700 dark:text-gray-300">{{ row.api_key_name || '-' }}</span>
        </template>

        <template #cell-group_name="{ row }">
          <span v-if="row.group_name" class="inline-flex items-center rounded bg-indigo-100 px-2 py-0.5 text-xs font-medium text-indigo-800 dark:bg-indigo-900 dark:text-indigo-200">
            {{ row.group_name }}
          </span>
          <span v-else class="text-sm text-gray-400 dark:text-gray-500">-</span>
        </template>

        <template #cell-status_code="{ row }">
          <span
            class="inline-flex items-center rounded px-2 py-0.5 text-xs font-semibold tabular-nums"
            :class="statusBadgeClass(row.status_code)"
          >
            {{ row.status_code }}
          </span>
        </template>

        <template #cell-error_category="{ row }">
          <span class="inline-flex items-center rounded bg-gray-100 px-2 py-0.5 text-xs font-medium text-gray-700 dark:bg-dark-700 dark:text-gray-300">
            {{ categoryLabel(row.error_category) }}
          </span>
        </template>

        <template #cell-duration_ms="{ row }">
          <span class="text-sm tabular-nums text-gray-600 dark:text-gray-400">
            {{ row.duration_ms != null ? formatDuration(row.duration_ms) : '-' }}
          </span>
        </template>

        <template #cell-message="{ row }">
          <span class="block max-w-[320px] truncate text-xs text-gray-600 dark:text-gray-300" :title="row.message">
            {{ row.message || '-' }}
          </span>
        </template>

        <template #cell-actions="{ row }">
          <button
            type="button"
            data-testid="user-error-detail-btn"
            class="text-xs font-medium text-primary-700 underline decoration-dotted underline-offset-2 hover:text-primary-800 dark:text-primary-300 dark:hover:text-primary-200"
            @click="openDetail(row)"
          >
            {{ t('usage.errors.viewDetails') }}
          </button>
        </template>

        <template #empty>
          <EmptyState :message="t('usage.errors.empty')" />
        </template>
      </DataTable>

      <div v-if="pagination.total > 0" class="border-t border-gray-200 px-4 py-3 dark:border-dark-700">
        <Pagination
          :page="pagination.page"
          :total="pagination.total"
          :page-size="pagination.page_size"
          @update:page="handlePageChange"
          @update:pageSize="handlePageSizeChange"
        />
      </div>
    </div>

    <BaseDialog
      :show="detailVisible"
      :title="t('usage.errors.detailTitle')"
      width="normal"
      @close="closeDetail"
    >
      <div v-if="detailLoading" class="py-8 text-center text-sm text-gray-500 dark:text-gray-400">
        {{ t('common.loading') }}
      </div>
      <div v-else-if="detailError" role="alert" class="py-6 text-center text-sm text-rose-600 dark:text-rose-400">
        {{ detailError }}
      </div>
      <dl v-else-if="detailItem" data-testid="user-error-detail-modal" class="space-y-3 text-sm">
        <div class="grid grid-cols-3 gap-2">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.time') }}</dt>
          <dd class="col-span-2 text-gray-900 dark:text-white">{{ formatDateTime(detailItem.created_at) }}</dd>
        </div>
        <div class="grid grid-cols-3 gap-2">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.model') }}</dt>
          <dd class="col-span-2 font-mono text-gray-900 dark:text-white">{{ detailItem.model || '-' }}</dd>
        </div>
        <div class="grid grid-cols-3 gap-2">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.apiKeyFilter') }}</dt>
          <dd class="col-span-2 text-gray-900 dark:text-white">{{ detailItem.api_key_name || '-' }}</dd>
        </div>
        <div class="grid grid-cols-3 gap-2">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.errors.group') }}</dt>
          <dd class="col-span-2 text-gray-900 dark:text-white">{{ detailItem.group_name || '-' }}</dd>
        </div>
        <div class="grid grid-cols-3 gap-2">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.errors.statusCode') }}</dt>
          <dd class="col-span-2">
            <span class="inline-flex items-center rounded px-2 py-0.5 text-xs font-semibold tabular-nums" :class="statusBadgeClass(detailItem.status_code)">
              {{ detailItem.status_code }}
            </span>
          </dd>
        </div>
        <div class="grid grid-cols-3 gap-2">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.errors.category') }}</dt>
          <dd class="col-span-2 text-gray-900 dark:text-white">{{ categoryLabel(detailItem.error_category) }}</dd>
        </div>
        <div class="grid grid-cols-3 gap-2">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.duration') }}</dt>
          <dd class="col-span-2 tabular-nums text-gray-900 dark:text-white">
            {{ detailItem.duration_ms != null ? formatDuration(detailItem.duration_ms) : '-' }}
          </dd>
        </div>
        <div class="space-y-1">
          <dt class="text-gray-500 dark:text-gray-400">{{ t('usage.errors.message') }}</dt>
          <dd class="whitespace-pre-wrap break-words rounded-lg border border-gray-200 bg-gray-50 p-3 text-xs text-gray-800 dark:border-dark-700 dark:bg-dark-800 dark:text-gray-200">
            {{ detailItem.message || '-' }}
          </dd>
        </div>
      </dl>

      <template #footer>
        <div class="flex justify-end">
          <button type="button" class="btn btn-secondary btn-sm" @click="closeDetail">
            {{ t('common.close') }}
          </button>
        </div>
      </template>
    </BaseDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { usageAPI } from '@/api'
import { useAppStore } from '@/stores/app'
import DataTable from '@/components/common/DataTable.vue'
import Pagination from '@/components/common/Pagination.vue'
import EmptyState from '@/components/common/EmptyState.vue'
import Select, { type SelectOption } from '@/components/common/Select.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import type { Column } from '@/components/common/types'
import type { UserErrorRequest } from '@/types'
import { formatDateTime } from '@/utils/format'
import { formatDuration } from '@/utils/duration'

const HIDDEN_COLUMNS_KEY = 'user-usage-errors-hidden-columns-v1'
const ALWAYS_VISIBLE = ['created_at', 'status_code', 'actions']
const DEFAULT_HIDDEN: string[] = []

const props = withDefaults(
  defineProps<{
    active?: boolean
    startDate: string
    endDate: string
    apiKeyId?: number
  }>(),
  {
    active: false,
    apiKeyId: undefined,
  },
)

const { t } = useI18n()
const appStore = useAppStore()

const rows = ref<UserErrorRequest[]>([])
const loading = ref(false)
const disabledMessage = ref('')
const pagination = reactive({ page: 1, page_size: 20, total: 0 })
const sortState = reactive({ sort_by: 'created_at', sort_order: 'desc' as 'asc' | 'desc' })

const localFilters = reactive<{ error_category: string | null }>({
  error_category: null,
})
const statusCodeInput = ref('')
const modelInput = ref('')

const detailVisible = ref(false)
const detailLoading = ref(false)
const detailError = ref('')
const detailItem = ref<UserErrorRequest | null>(null)

const showColumnDropdown = ref(false)
const columnDropdownRef = ref<HTMLElement | null>(null)
const hiddenColumns = reactive<Set<string>>(new Set(DEFAULT_HIDDEN))

let listReqSeq = 0
let detailReqSeq = 0
let listAbortController: AbortController | null = null

const categoryOptions = computed<SelectOption[]>(() => [
  { value: null, label: t('usage.errors.allCategories') },
  { value: 'auth', label: t('usage.errors.categories.auth') },
  { value: 'rate_limit', label: t('usage.errors.categories.rate_limit') },
  { value: 'quota', label: t('usage.errors.categories.quota') },
  { value: 'invalid_request', label: t('usage.errors.categories.invalid_request') },
  { value: 'upstream', label: t('usage.errors.categories.upstream') },
  { value: 'service_unavailable', label: t('usage.errors.categories.service_unavailable') },
  { value: 'internal', label: t('usage.errors.categories.internal') },
  { value: 'other', label: t('usage.errors.categories.other') },
])

const allColumns = computed<Column[]>(() => [
  { key: 'created_at', label: t('usage.time'), sortable: true },
  { key: 'model', label: t('usage.model'), sortable: false },
  { key: 'api_key_name', label: t('usage.apiKeyFilter'), sortable: false },
  { key: 'group_name', label: t('usage.errors.group'), sortable: false },
  { key: 'status_code', label: t('usage.errors.statusCode'), sortable: true },
  { key: 'error_category', label: t('usage.errors.category'), sortable: false },
  { key: 'duration_ms', label: t('usage.duration'), sortable: false },
  { key: 'message', label: t('usage.errors.message'), sortable: false },
  { key: 'actions', label: t('common.actions'), sortable: false },
])

const toggleableColumns = computed(() =>
  allColumns.value.filter((c) => !ALWAYS_VISIBLE.includes(c.key)),
)

const visibleColumns = computed(() =>
  allColumns.value.filter((c) => ALWAYS_VISIBLE.includes(c.key) || !hiddenColumns.has(c.key)),
)

function loadSavedColumns() {
  try {
    const raw = localStorage.getItem(HIDDEN_COLUMNS_KEY)
    if (!raw) return
    const parsed = JSON.parse(raw)
    if (Array.isArray(parsed)) {
      hiddenColumns.clear()
      parsed.filter((k): k is string => typeof k === 'string').forEach((k) => hiddenColumns.add(k))
    }
  } catch {
    // Ignore storage errors.
  }
}

function toggleColumn(key: string) {
  if (hiddenColumns.has(key)) hiddenColumns.delete(key)
  else hiddenColumns.add(key)
  try {
    localStorage.setItem(HIDDEN_COLUMNS_KEY, JSON.stringify([...hiddenColumns]))
  } catch {
    // Ignore storage errors.
  }
}

function categoryLabel(cat: string): string {
  const key = `usage.errors.categories.${cat || 'other'}`
  const translated = t(key)
  return translated === key ? cat || '-' : translated
}

function statusBadgeClass(code: number): string {
  if (code >= 500) return 'bg-rose-100 text-rose-700 dark:bg-rose-900/30 dark:text-rose-300'
  if (code === 429) return 'bg-amber-100 text-amber-700 dark:bg-amber-900/30 dark:text-amber-300'
  if (code >= 400) return 'bg-orange-100 text-orange-700 dark:bg-orange-900/30 dark:text-orange-300'
  return 'bg-gray-100 text-gray-700 dark:bg-dark-700 dark:text-gray-300'
}

function getUserTimezone(): string | undefined {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone
  } catch {
    return undefined
  }
}

function sanitizeUserError(raw: UserErrorRequest): UserErrorRequest {
  return {
    id: raw.id,
    created_at: raw.created_at,
    model: raw.model,
    api_key_id: raw.api_key_id,
    api_key_name: raw.api_key_name,
    group_name: raw.group_name,
    status_code: raw.status_code,
    error_category: raw.error_category,
    duration_ms: raw.duration_ms,
    message: raw.message,
  }
}

async function loadErrors() {
  if (!props.active) return
  listAbortController?.abort()
  const controller = new AbortController()
  listAbortController = controller
  const seq = ++listReqSeq
  loading.value = true
  disabledMessage.value = ''
  try {
    const statusParsed = statusCodeInput.value.trim() ? Number(statusCodeInput.value.trim()) : undefined
    const response = await usageAPI.listErrors(
      {
        page: pagination.page,
        page_size: Math.min(pagination.page_size, 100),
        start_date: props.startDate || undefined,
        end_date: props.endDate || undefined,
        timezone: getUserTimezone(),
        api_key_id: props.apiKeyId,
        model: modelInput.value.trim() || undefined,
        status_code:
          statusParsed !== undefined && Number.isInteger(statusParsed) && statusParsed >= 100
            ? statusParsed
            : undefined,
        error_category: localFilters.error_category || undefined,
        sort_by: sortState.sort_by,
        sort_order: sortState.sort_order,
      },
      { signal: controller.signal },
    )
    if (seq !== listReqSeq || controller.signal.aborted) return
    rows.value = (response.items || []).map(sanitizeUserError)
    pagination.total = response.total || 0
  } catch (error: any) {
    if (seq !== listReqSeq || controller.signal.aborted) return
    if (error?.name === 'AbortError' || error?.code === 'ERR_CANCELED') return
    if (error?.status === 403 || error?.response?.status === 403) {
      rows.value = []
      pagination.total = 0
      disabledMessage.value = t('usage.errors.disabled')
      return
    }
    appStore.showError(t('usage.errors.failedToLoad'))
  } finally {
    if (seq === listReqSeq) loading.value = false
  }
}

function applyFilters() {
  pagination.page = 1
  void loadErrors()
}

function resetFilters() {
  localFilters.error_category = null
  statusCodeInput.value = ''
  modelInput.value = ''
  pagination.page = 1
  void loadErrors()
}

function handlePageChange(page: number) {
  pagination.page = page
  void loadErrors()
}

function handlePageSizeChange(size: number) {
  pagination.page_size = Math.min(size, 100)
  pagination.page = 1
  void loadErrors()
}

function handleSort(key: string, order: 'asc' | 'desc') {
  sortState.sort_by = key
  sortState.sort_order = order
  pagination.page = 1
  void loadErrors()
}

async function openDetail(row: UserErrorRequest) {
  const seq = ++detailReqSeq
  detailVisible.value = true
  detailLoading.value = true
  detailError.value = ''
  detailItem.value = null
  try {
    const detail = await usageAPI.getErrorDetail(row.id)
    if (seq !== detailReqSeq) return
    detailItem.value = sanitizeUserError(detail)
  } catch {
    if (seq !== detailReqSeq) return
    detailError.value = t('usage.errors.detailLoadFailed')
  } finally {
    if (seq === detailReqSeq) detailLoading.value = false
  }
}

function closeDetail() {
  ++detailReqSeq
  detailVisible.value = false
  detailLoading.value = false
  detailError.value = ''
  detailItem.value = null
}

function handleDocumentClick(event: MouseEvent) {
  if (columnDropdownRef.value && !columnDropdownRef.value.contains(event.target as Node)) {
    showColumnDropdown.value = false
  }
}

watch(
  [() => props.active, () => props.startDate, () => props.endDate, () => props.apiKeyId],
  ([active], prev) => {
    if (!active) return
    const filterChanged =
      prev && (prev[1] !== props.startDate || prev[2] !== props.endDate || prev[3] !== props.apiKeyId)
    if (filterChanged) pagination.page = 1
    void loadErrors()
  },
  { immediate: true },
)

onMounted(() => {
  loadSavedColumns()
  document.addEventListener('click', handleDocumentClick)
})

onUnmounted(() => {
  ++listReqSeq
  ++detailReqSeq
  listAbortController?.abort()
  document.removeEventListener('click', handleDocumentClick)
})
</script>
