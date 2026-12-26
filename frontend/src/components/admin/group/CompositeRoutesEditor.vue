<template>
  <BaseDialog
    :show="show"
    :title="t('admin.groups.compositeRoutes.titleWithGroup', { name: groupName })"
    width="wide"
    @close="emit('close')"
  >
    <div class="grid gap-5 lg:grid-cols-[minmax(0,1.15fr)_minmax(320px,0.85fr)]" data-testid="composite-routes-editor">
      <section class="min-w-0">
        <div class="mb-3 flex items-center justify-between gap-3">
          <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
            {{ t('admin.groups.compositeRoutes.routes') }}
          </h3>
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :disabled="loading"
            :aria-label="t('common.refresh')"
            data-testid="composite-routes-refresh"
            @click="loadRoutes"
          >
            <Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />
          </button>
        </div>

        <div class="overflow-hidden rounded-lg border border-gray-200 dark:border-dark-600">
          <div v-if="loading" class="flex h-36 items-center justify-center text-sm text-gray-500 dark:text-gray-400">
            {{ t('common.loading') }}
          </div>
          <div v-else-if="routes.length === 0" class="flex h-36 items-center justify-center text-sm text-gray-500 dark:text-gray-400">
            {{ t('admin.groups.compositeRoutes.empty') }}
          </div>
          <div v-else class="overflow-x-auto">
            <table class="min-w-full divide-y divide-gray-200 text-sm dark:divide-dark-600">
              <thead class="bg-gray-50 text-left text-xs font-medium uppercase tracking-wide text-gray-500 dark:bg-dark-800 dark:text-gray-400">
                <tr>
                  <th class="px-3 py-2">{{ t('admin.groups.compositeRoutes.publicModel') }}</th>
                  <th class="px-3 py-2">{{ t('admin.groups.compositeRoutes.target') }}</th>
                  <th class="px-3 py-2">{{ t('admin.groups.compositeRoutes.scope') }}</th>
                  <th class="px-3 py-2 text-right">{{ t('admin.groups.columns.actions') }}</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-gray-100 bg-white dark:divide-dark-700 dark:bg-dark-900">
                <tr v-for="route in routes" :key="route.id" :class="!route.enabled && 'opacity-60'" :data-route-id="route.id">
                  <td class="max-w-[15rem] px-3 py-2">
                    <div class="break-all font-medium text-gray-900 dark:text-white">{{ route.public_model }}</div>
                    <div class="mt-1 flex flex-wrap items-center gap-1.5">
                      <span class="badge badge-gray">{{ t(`admin.groups.compositeRoutes.match.${route.match_type}`) }}</span>
                      <span v-if="!route.enabled" class="badge badge-danger">{{ t('admin.groups.compositeRoutes.disabled') }}</span>
                    </div>
                  </td>
                  <td class="px-3 py-2">
                    <div class="flex items-center gap-1.5 text-gray-900 dark:text-white">
                      <PlatformIcon :platform="route.target_platform" size="xs" />
                      <span>{{ t(`admin.groups.platforms.${route.target_platform}`, route.target_platform) }}</span>
                    </div>
                    <div class="mt-1 break-all text-xs text-gray-500 dark:text-gray-400">{{ route.upstream_model || route.public_model }}</div>
                  </td>
                  <td class="px-3 py-2">
                    <div class="text-gray-700 dark:text-gray-300">{{ t(`admin.groups.compositeRoutes.endpoints.${endpointLocaleKey(route.endpoint)}`) }}</div>
                    <div class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.groups.compositeRoutes.priority') }}: {{ route.priority }}</div>
                  </td>
                  <td class="px-3 py-2">
                    <div class="flex justify-end gap-1">
                      <button
                        type="button"
                        role="switch"
                        :aria-checked="route.enabled"
                        :aria-label="t('admin.groups.compositeRoutes.toggleEnabled', { model: route.public_model })"
                        :disabled="routeActionIDs.has(route.id)"
                        class="rounded p-1.5 text-xs text-gray-500 hover:bg-gray-100 disabled:opacity-50 dark:hover:bg-dark-700"
                        :data-testid="`composite-route-enabled-${route.id}`"
                        @click="toggleEnabled(route)"
                      >
                        {{ route.enabled ? t('admin.groups.compositeRoutes.enabled') : t('admin.groups.compositeRoutes.disabled') }}
                      </button>
                      <button type="button" class="rounded p-1.5 text-gray-500 hover:bg-gray-100 hover:text-primary-600 dark:hover:bg-dark-700 dark:hover:text-primary-400" :aria-label="t('common.edit')" :data-testid="`composite-route-edit-${route.id}`" @click="editRoute(route)">
                        <Icon name="edit" size="sm" />
                      </button>
                      <button type="button" class="rounded p-1.5 text-gray-500 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-900/20 dark:hover:text-red-400" :aria-label="t('common.delete')" :data-testid="`composite-route-delete-${route.id}`" @click="deleteTarget = route">
                        <Icon name="trash" size="sm" />
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>

      <section class="space-y-5">
        <form class="space-y-3" data-testid="composite-route-form" @submit.prevent="saveRoute">
          <div class="flex items-center justify-between gap-3">
            <h3 class="text-sm font-semibold text-gray-900 dark:text-white">
              {{ editingRouteID ? t('admin.groups.compositeRoutes.editRoute') : t('admin.groups.compositeRoutes.addRoute') }}
            </h3>
            <button v-if="editingRouteID" type="button" class="text-xs font-medium text-gray-500 hover:text-gray-700 dark:text-gray-400 dark:hover:text-gray-200" data-testid="composite-route-cancel-edit" @click="resetForm">
              {{ t('common.cancel') }}
            </button>
          </div>

          <div>
            <label class="input-label" for="composite-route-public-model">{{ t('admin.groups.compositeRoutes.publicModel') }}</label>
            <input id="composite-route-public-model" v-model.trim="form.public_model" type="text" class="input" required minlength="1" maxlength="200" data-testid="composite-route-public-model" />
            <p v-if="fieldErrors.public_model" class="mt-1 text-xs text-red-600" data-testid="composite-route-error-public-model">{{ validationMessage('public_model', fieldErrors.public_model) }}</p>
          </div>

          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <label class="input-label" for="composite-route-match-type">{{ t('admin.groups.compositeRoutes.matchType') }}</label>
              <select id="composite-route-match-type" v-model="form.match_type" class="input" :aria-describedby="form.match_type === 'prefix' ? 'composite-route-prefix-hint' : undefined" data-testid="composite-route-match-type">
                <option value="exact">{{ t('admin.groups.compositeRoutes.match.exact') }}</option>
                <option value="prefix">{{ t('admin.groups.compositeRoutes.match.prefix') }}</option>
              </select>
              <p v-if="form.match_type === 'prefix'" id="composite-route-prefix-hint" class="mt-1 text-xs text-gray-500 dark:text-gray-400" data-testid="composite-route-prefix-hint">
                {{ t('admin.groups.compositeRoutes.prefixHint') }}
              </p>
            </div>
            <div>
              <label class="input-label" for="composite-route-endpoint">{{ t('admin.groups.compositeRoutes.endpoint') }}</label>
              <select id="composite-route-endpoint" v-model="form.endpoint" class="input" data-testid="composite-route-endpoint">
                <option v-for="endpoint in COMPOSITE_ROUTE_ENDPOINTS" :key="endpoint" :value="endpoint">{{ t(`admin.groups.compositeRoutes.endpoints.${endpointLocaleKey(endpoint)}`) }}</option>
              </select>
              <p v-if="fieldErrors.endpoint" class="mt-1 text-xs text-red-600">{{ validationMessage('endpoint', fieldErrors.endpoint) }}</p>
            </div>
          </div>

          <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <div>
              <label class="input-label" for="composite-route-target-platform">{{ t('admin.groups.compositeRoutes.targetPlatform') }}</label>
              <select id="composite-route-target-platform" v-model="form.target_platform" class="input" data-testid="composite-route-target-platform">
                <option v-for="platform in COMPOSITE_ROUTE_TARGET_PLATFORMS" :key="platform" :value="platform">{{ t(`admin.groups.platforms.${platform}`, platform) }}</option>
              </select>
              <p v-if="fieldErrors.target_platform" class="mt-1 text-xs text-red-600">{{ validationMessage('target_platform', fieldErrors.target_platform) }}</p>
            </div>
            <div>
              <label class="input-label" for="composite-route-priority">{{ t('admin.groups.compositeRoutes.priority') }}</label>
              <input id="composite-route-priority" v-model.number="form.priority" type="number" min="-2147483648" max="2147483647" step="1" class="input" required data-testid="composite-route-priority" />
              <p v-if="fieldErrors.priority" class="mt-1 text-xs text-red-600" data-testid="composite-route-error-priority">{{ validationMessage('priority', fieldErrors.priority) }}</p>
            </div>
          </div>

          <div>
            <label class="input-label" for="composite-route-upstream-model">{{ t('admin.groups.compositeRoutes.upstreamModel') }}</label>
            <input id="composite-route-upstream-model" v-model.trim="form.upstream_model" type="text" maxlength="200" class="input" data-testid="composite-route-upstream-model" />
            <p v-if="fieldErrors.upstream_model" class="mt-1 text-xs text-red-600">{{ validationMessage('upstream_model', fieldErrors.upstream_model) }}</p>
          </div>

          <div>
            <label class="input-label" for="composite-route-notes">{{ t('admin.groups.compositeRoutes.notes') }}</label>
            <textarea id="composite-route-notes" v-model.trim="form.notes" rows="2" maxlength="2000" class="input" data-testid="composite-route-notes"></textarea>
            <p v-if="fieldErrors.notes" class="mt-1 text-xs text-red-600" data-testid="composite-route-error-notes">{{ validationMessage('notes', fieldErrors.notes) }}</p>
          </div>

          <div class="flex items-center justify-between gap-3">
            <label class="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
              <input v-model="form.enabled" type="checkbox" class="h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500 dark:border-dark-600 dark:bg-dark-700" data-testid="composite-route-enabled" />
              {{ t('admin.groups.compositeRoutes.enabled') }}
            </label>
            <button type="submit" class="btn btn-primary" :disabled="saving" data-testid="composite-route-save">
              {{ saving ? t('common.saving') : editingRouteID ? t('common.update') : t('common.create') }}
            </button>
          </div>
        </form>

        <section class="border-t border-gray-200 pt-4 dark:border-dark-600" data-testid="composite-route-preview">
          <h3 class="mb-3 text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.groups.compositeRoutes.preview') }}</h3>
          <div class="space-y-3">
            <div>
              <label class="input-label" for="composite-preview-model">{{ t('admin.groups.compositeRoutes.previewModel') }}</label>
              <input id="composite-preview-model" v-model.trim="previewModel" type="text" maxlength="200" class="input" data-testid="composite-preview-model" @keyup.enter="runPreview" />
            </div>
            <div class="flex gap-2">
              <select v-model="previewEndpoint" class="input min-w-0 flex-1" :aria-label="t('admin.groups.compositeRoutes.endpoint')" data-testid="composite-preview-endpoint">
                <option v-for="endpoint in COMPOSITE_ROUTE_ENDPOINTS" :key="endpoint" :value="endpoint">{{ t(`admin.groups.compositeRoutes.endpoints.${endpointLocaleKey(endpoint)}`) }}</option>
              </select>
              <button type="button" class="btn btn-secondary" :disabled="previewing || !previewModel.trim()" data-testid="composite-preview-run" @click="runPreview">
                {{ previewing ? t('common.loading') : t('admin.groups.compositeRoutes.runPreview') }}
              </button>
            </div>
            <p v-if="previewErrors.model" class="text-xs text-red-600" data-testid="composite-preview-error">{{ t('admin.groups.compositeRoutes.validation.previewModelRequired') }}</p>
            <div
              v-if="previewResult"
              class="rounded-lg border border-gray-200 bg-gray-50 p-3 text-sm dark:border-dark-600 dark:bg-dark-800"
              data-testid="composite-preview-result"
              :data-matched="previewResult.matched"
              :data-ambiguous="isPreviewAmbiguous ? 'true' : undefined"
            >
              <div v-if="isPreviewAmbiguous" class="space-y-2 text-gray-700 dark:text-gray-300">
                <span class="badge badge-warning">{{ sourceLabel('ambiguity') }}</span>
                <p>{{ t('admin.groups.compositeRoutes.ambiguityHint') }}</p>
                <div v-if="previewResult.candidate_platforms?.length" class="flex flex-wrap items-center gap-2">
                  <span>{{ t('admin.groups.compositeRoutes.candidatePlatforms') }}</span>
                  <ul class="flex flex-wrap gap-2">
                    <li v-for="platform in previewResult.candidate_platforms" :key="platform" class="badge badge-gray break-all">
                      {{ t(`admin.groups.platforms.${platform}`, platform) }}
                    </li>
                  </ul>
                </div>
              </div>
              <template v-else>
                <div class="mb-2 flex flex-wrap items-center gap-2">
                  <span :class="['badge', previewResult.matched ? 'badge-success' : 'badge-gray']">
                    {{ previewResult.matched ? t('admin.groups.compositeRoutes.matched') : t('admin.groups.compositeRoutes.notMatched') }}
                  </span>
                  <span class="badge badge-gray">{{ sourceLabel(previewResult.source) }}</span>
                </div>
                <div v-if="previewResult.matched" class="space-y-1 text-gray-700 dark:text-gray-300">
                  <div v-if="previewResult.target_platform">{{ t('admin.groups.compositeRoutes.targetPlatform') }}: {{ t(`admin.groups.platforms.${previewResult.target_platform}`, previewResult.target_platform) }}</div>
                  <div v-if="previewResult.upstream_model" class="break-all">{{ t('admin.groups.compositeRoutes.upstreamModel') }}: {{ previewResult.upstream_model }}</div>
                  <div v-if="previewResult.rule === null && previewResult.source === 'detector'" class="text-xs text-gray-500 dark:text-gray-400" data-testid="composite-preview-no-rule">{{ t('admin.groups.compositeRoutes.noExplicitRule') }}</div>
                  <div v-else-if="previewResult.rule" class="break-all text-xs text-gray-500 dark:text-gray-400" data-testid="composite-preview-rule">{{ t('admin.groups.compositeRoutes.rule') }}: {{ previewResult.rule.public_model }} ({{ t(`admin.groups.compositeRoutes.match.${previewResult.rule.match_type}`) }})</div>
                </div>
                <div v-else class="text-gray-500 dark:text-gray-400" data-testid="composite-preview-unmatched">{{ t('admin.groups.compositeRoutes.unmatchedHint') }}</div>
              </template>
            </div>
          </div>
        </section>
      </section>

      <p v-if="displayedError" class="lg:col-span-2 rounded-lg bg-red-50 p-3 text-sm text-red-700 dark:bg-red-900/20 dark:text-red-300" role="alert" data-testid="composite-routes-error">{{ displayedError }}</p>
      <p v-if="successMessage" class="lg:col-span-2 rounded-lg bg-green-50 p-3 text-sm text-green-700 dark:bg-green-900/20 dark:text-green-300" role="status" data-testid="composite-routes-success">{{ successMessage }}</p>
    </div>

    <template #footer>
      <div class="flex justify-end pt-4">
        <button type="button" class="btn btn-secondary" data-testid="composite-routes-close" @click="emit('close')">{{ t('common.close') }}</button>
      </div>
    </template>

    <ConfirmDialog
      :show="deleteTarget !== null"
      :title="t('admin.groups.compositeRoutes.deleteTitle')"
      :message="t('admin.groups.compositeRoutes.deleteConfirm', { model: deleteTarget?.public_model ?? '' })"
      :confirm-text="t('common.delete')"
      :cancel-text="t('common.cancel')"
      :danger="true"
      @confirm="confirmDelete"
      @cancel="deleteTarget = null"
    />
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import {
  createCompositeRoute,
  deleteCompositeRoute,
  listCompositeRoutes,
  previewCompositeRoute,
  updateCompositeRoute
} from '@/api/admin/groups'
import type {
  CompositeModelRoute,
  CompositeModelRouteInput,
  CompositeRouteEndpoint,
  CompositeRoutePreview,
  CompositeRouteTargetPlatform
} from '@/types'
import {
  COMPOSITE_ROUTE_ENDPOINTS,
  COMPOSITE_ROUTE_TARGET_PLATFORMS,
  validateCompositeRouteInput,
  type CompositeRouteValidationErrors,
  type CompositeRouteValidationField
} from './compositeRouteValidation'
import { extractApiErrorMessage } from '@/utils/apiError'

interface Props {
  show: boolean
  groupId: number
  groupName: string
}

const props = defineProps<Props>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()

interface RouteFormState {
  public_model: string
  match_type: 'exact' | 'prefix'
  target_platform: CompositeRouteTargetPlatform
  upstream_model: string
  endpoint: CompositeRouteEndpoint
  priority: number
  enabled: boolean
  notes: string
}

const emptyForm = (): RouteFormState => ({
  public_model: '',
  match_type: 'exact',
  target_platform: 'openai',
  upstream_model: '',
  endpoint: 'any',
  priority: 100,
  enabled: true,
  notes: ''
})

const routes = ref<CompositeModelRoute[]>([])
const loading = ref(false)
const saving = ref(false)
const previewing = ref(false)
const previewModel = ref('')
const previewEndpoint = ref<CompositeRouteEndpoint>('any')
const previewResult = ref<CompositeRoutePreview | null>(null)
const errorMessage = ref('')
const successMessage = ref('')
const editingRouteID = ref<number | null>(null)
const deleteTarget = ref<CompositeModelRoute | null>(null)
const routeActionIDs = ref(new Set<number>())
const form = reactive<RouteFormState>(emptyForm())
const fieldErrors = ref<CompositeRouteValidationErrors>({})
const previewErrors = ref<{ model?: boolean; request?: string }>({})
const displayedError = computed(() => errorMessage.value || previewErrors.value.request)
const isPreviewAmbiguous = computed(() =>
  previewResult.value?.source === 'ambiguity' || previewResult.value?.ambiguous === true
)
const hasError = computed(() => Object.keys(fieldErrors.value).length > 0)
let loadRequestId = 0
let previewRequestId = 0

const endpointLocaleKey = (endpoint: CompositeRouteEndpoint): string => endpoint === 'count_tokens'
  ? 'countTokens'
  : endpoint === 'chat_completions'
    ? 'chatCompletions'
    : endpoint

function validationMessage(field: CompositeRouteValidationField, code: string): string {
  return t(`admin.groups.compositeRoutes.validation.${field}.${code}`)
}

function sourceLabel(source: string): string {
  const key = `admin.groups.compositeRoutes.sources.${source}`
  const translated = t(key)
  return translated === key ? source : translated
}

function setForm(state: RouteFormState): void {
  Object.assign(form, state)
  fieldErrors.value = {}
}

function resetForm(): void {
  editingRouteID.value = null
  setForm(emptyForm())
}

function clearPreview(): void {
  previewRequestId += 1
  previewing.value = false
  previewResult.value = null
  previewErrors.value = {}
}

function editRoute(route: CompositeModelRoute): void {
  editingRouteID.value = route.id
  setForm({
    public_model: route.public_model,
    match_type: route.match_type,
    target_platform: route.target_platform,
    upstream_model: route.upstream_model,
    endpoint: route.endpoint,
    priority: route.priority,
    enabled: route.enabled,
    notes: route.notes
  })
}

function apiInput(): CompositeModelRouteInput {
  return {
    public_model: form.public_model.trim(),
    match_type: form.match_type,
    target_platform: form.target_platform,
    upstream_model: form.upstream_model.trim(),
    endpoint: form.endpoint,
    priority: form.priority,
    enabled: form.enabled,
    notes: form.notes.trim()
  }
}

async function loadRoutes(): Promise<void> {
  if (!props.show) return
  const requestId = ++loadRequestId
  const targetGroupId = props.groupId
  loading.value = true
  errorMessage.value = ''
  try {
    const loadedRoutes = await listCompositeRoutes(targetGroupId)
    if (requestId !== loadRequestId || !props.show || props.groupId !== targetGroupId) return
    routes.value = loadedRoutes
  } catch (error) {
    if (requestId !== loadRequestId || !props.show || props.groupId !== targetGroupId) return
    errorMessage.value = extractApiErrorMessage(error, t('admin.groups.compositeRoutes.failedToLoad')) || t('admin.groups.compositeRoutes.failedToLoad')
  } finally {
    if (requestId === loadRequestId) loading.value = false
  }
}

async function saveRoute(): Promise<void> {
  if (saving.value) return
  const payload = apiInput()
  fieldErrors.value = validateCompositeRouteInput(payload)
  if (hasError.value) return

  saving.value = true
  errorMessage.value = ''
  successMessage.value = ''
  try {
    if (editingRouteID.value === null) {
      await createCompositeRoute(props.groupId, payload)
      successMessage.value = t('admin.groups.compositeRoutes.routeCreated')
    } else {
      await updateCompositeRoute(props.groupId, editingRouteID.value, payload)
      successMessage.value = t('admin.groups.compositeRoutes.routeUpdated')
    }
    clearPreview()
    resetForm()
    await loadRoutes()
  } catch (error) {
    errorMessage.value = extractApiErrorMessage(error, t('admin.groups.compositeRoutes.failedToSave')) || t('admin.groups.compositeRoutes.failedToSave')
  } finally {
    saving.value = false
  }
}

async function toggleEnabled(route: CompositeModelRoute): Promise<void> {
  if (routeActionIDs.value.has(route.id)) return
  const nextIDs = new Set(routeActionIDs.value)
  nextIDs.add(route.id)
  routeActionIDs.value = nextIDs
  errorMessage.value = ''
  successMessage.value = ''
  try {
    await updateCompositeRoute(props.groupId, route.id, { enabled: !route.enabled })
    clearPreview()
    successMessage.value = t('admin.groups.compositeRoutes.routeUpdated')
    await loadRoutes()
  } catch (error) {
    errorMessage.value = extractApiErrorMessage(error, t('admin.groups.compositeRoutes.failedToSave')) || t('admin.groups.compositeRoutes.failedToSave')
  } finally {
    const remainingIDs = new Set(routeActionIDs.value)
    remainingIDs.delete(route.id)
    routeActionIDs.value = remainingIDs
  }
}

async function confirmDelete(): Promise<void> {
  const target = deleteTarget.value
  if (!target) return
  errorMessage.value = ''
  successMessage.value = ''
  try {
    await deleteCompositeRoute(props.groupId, target.id)
    clearPreview()
    deleteTarget.value = null
    successMessage.value = t('admin.groups.compositeRoutes.routeDeleted')
    if (editingRouteID.value === target.id) resetForm()
    await loadRoutes()
  } catch (error) {
    errorMessage.value = extractApiErrorMessage(error, t('admin.groups.compositeRoutes.failedToDelete')) || t('admin.groups.compositeRoutes.failedToDelete')
  }
}

async function runPreview(): Promise<void> {
  if (previewing.value) return
  const model = previewModel.value.trim()
  previewErrors.value = model.length === 0 || Array.from(model).length > 200 ? { model: true } : {}
  previewResult.value = null
  if (previewErrors.value.model) return

  const requestId = ++previewRequestId
  const targetGroupId = props.groupId
  previewing.value = true
  errorMessage.value = ''
  try {
    const result = await previewCompositeRoute(targetGroupId, {
      model,
      endpoint: previewEndpoint.value
    })
    if (requestId !== previewRequestId || !props.show || props.groupId !== targetGroupId) return
    previewResult.value = result
  } catch (error) {
    if (requestId !== previewRequestId || !props.show || props.groupId !== targetGroupId) return
    const fallback = t('admin.groups.compositeRoutes.failedToPreview')
    previewErrors.value = { request: extractApiErrorMessage(error, fallback) || fallback }
  } finally {
    if (requestId === previewRequestId) previewing.value = false
  }
}

watch([previewModel, previewEndpoint], clearPreview)

watch(() => [props.show, props.groupId] as const, ([isVisible]) => {
  loadRequestId += 1
  loading.value = false
  clearPreview()
  deleteTarget.value = null
  if (!isVisible) return
  routes.value = []
  resetForm()
  previewModel.value = ''
  previewEndpoint.value = 'any'
  errorMessage.value = ''
  successMessage.value = ''
  void loadRoutes()
}, { immediate: true })

onBeforeUnmount(() => {
  loadRequestId += 1
  previewRequestId += 1
})
</script>
