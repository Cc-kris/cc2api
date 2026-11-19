<template>
  <section
    :aria-labelledby="titleId"
    data-testid="grok-model-diagnostics"
    class="min-w-0 rounded-lg border border-gray-200 bg-gray-50 p-3 text-sm dark:border-dark-600 dark:bg-dark-800/50"
  >
    <div class="flex flex-wrap items-start justify-between gap-2">
      <div class="min-w-0 space-y-1">
        <h3 :id="titleId" class="font-medium text-gray-900 dark:text-gray-100">{{ t(`${ns}.title`) }}</h3>
        <p class="text-gray-700 dark:text-gray-300" data-testid="grok-catalog-state" aria-live="polite">
          {{ t(`${ns}.states.${state}`) }} · {{ t(`${ns}.modelCount`, { count: catalog.models.length }) }}
          <template v-if="catalog.host"> · <span class="break-all">{{ catalog.host }}</span></template>
          <template v-if="lastSuccess"> · {{ t(`${ns}.lastSeen`, { time: lastSuccess }) }}</template>
        </p>
      </div>
      <button
        class="btn btn-secondary btn-sm min-h-11"
        type="button"
        data-testid="sync-grok-catalog"
        :disabled="busy !== null"
        @click="load(true)"
      >{{ t(busy === 'sync' ? `${ns}.syncing` : `${ns}.sync`) }}</button>
    </div>
    <p class="mt-2 text-xs text-gray-600 dark:text-gray-300">{{ t(`${ns}.savedOnly`) }}</p>
    <p v-if="busy === 'read' && !catalog.models.length" class="mt-2" data-testid="grok-catalog-loading">{{ t('common.loading') }}</p>
    <p v-if="failure" class="mt-2 text-red-700 dark:text-red-300" role="status" data-testid="grok-catalog-error">
      {{ t(`${ns}.${failure}`) }}
      <button v-if="failure === 'readFailed'" type="button" class="min-h-11 underline" @click="load(false)">{{ t(`${ns}.retry`) }}</button>
    </p>
    <p v-if="catalog.attempt === 'configured_fallback' || fallback" class="mt-2 text-amber-800 dark:text-amber-200">{{ t(`${ns}.fallback`) }}</p>
    <p v-else-if="catalog.attempt === 'failed'" class="mt-2 text-amber-800 dark:text-amber-200">{{ t(`${ns}.attemptFailed`) }}</p>
    <p v-if="missingCount > 0" class="mt-2 text-amber-800 dark:text-amber-200" data-testid="grok-catalog-missing">
      {{ t(`${ns}.missing`, { count: missingCount }) }}
    </p>
    <details :key="accountId" class="mt-2 border-t border-gray-200 dark:border-dark-600">
      <summary class="min-h-11 cursor-pointer py-3 font-medium text-gray-800 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-500 dark:text-gray-100">
        {{ t(`${ns}.details`) }}
      </summary>
      <div class="space-y-3 pb-2">
        <dl class="space-y-1">
          <div v-if="catalog.source || catalog.host">
            <dt class="font-medium text-gray-800 dark:text-gray-100">{{ t(`${ns}.${state === 'fresh' ? 'source' : 'historicalSource'}`) }}</dt>
            <dd class="break-all text-gray-700 dark:text-gray-300">
              {{ catalog.source ? t(`${ns}.upstream`) : t(`${ns}.unknown`) }}<template v-if="catalog.host"> · {{ catalog.host }}</template>
            </dd>
          </div>
          <div v-if="catalog.attemptAt">
            <dt class="font-medium text-gray-800 dark:text-gray-100">{{ t(`${ns}.lastAttempt`) }}</dt>
            <dd>{{ dateFormat.format(catalog.attemptAt) }} · {{ t(`${ns}.attempts.${catalog.attempt}`) }}</dd>
          </div>
        </dl>
        <div v-if="catalog.models.length">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <p class="font-medium">{{ t(`${ns}.${state === 'fresh' ? 'observedModels' : 'historicalModels'}`) }}</p>
            <button type="button" class="btn btn-secondary btn-sm min-h-11" @click="copyModels">{{ t(`${ns}.copy`) }}</button>
          </div>
          <p v-if="copyStatus" role="status">{{ t(`${ns}.${copyStatus}`) }}</p>
          <ul class="mt-1 flex flex-wrap gap-1">
            <li v-for="model in catalog.models" :key="model" class="min-w-0 max-w-full break-all rounded bg-gray-200 px-2 py-1 font-mono text-xs text-gray-800 dark:bg-dark-700 dark:text-gray-100">{{ model }}</li>
          </ul>
        </div>
        <div v-if="catalog.mappings.length">
          <p class="font-medium">{{ t(`${ns}.mapping`) }}</p>
          <ul class="mt-1 divide-y divide-gray-200 dark:divide-dark-600">
            <li v-for="(item, index) in catalog.mappings" :key="`${item.requested}-${index}`" class="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 py-2">
              <span class="min-w-0 break-all font-mono text-xs">
                {{ item.requested }}<template v-if="item.upstream"> → {{ item.upstream }}</template>
              </span>
              <span>{{ t(`${ns}.statuses.${effectiveStatus(item.status)}`) }}</span>
            </li>
          </ul>
        </div>
      </div>
    </details>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import * as accounts from '@/api/admin/accounts'
import type { GrokCatalogMappingStatus, GrokCatalogState } from '@/types'

const props = defineProps<{ accountId: number }>()
const { t, locale } = useI18n()
const ns = 'admin.accounts.grokCatalog'
const titleId = useId()
const states = ['unknown', 'fresh', 'stale', 'source_changed'] as const
const statuses = ['listed', 'not_listed', 'unverifiable', 'out_of_scope'] as const
const attempts = ['unknown', 'success', 'failed', 'configured_fallback'] as const

function own(value: unknown, key: PropertyKey): unknown {
  return value !== null && typeof value === 'object' && Object.prototype.hasOwnProperty.call(value, key)
    ? (value as Record<PropertyKey, unknown>)[key] : undefined
}

function oneOf<T extends string>(value: unknown, values: readonly T[], fallback: T): T {
  return typeof value === 'string' && (values as readonly string[]).includes(value) ? value as T : fallback
}

function ownArray(value: unknown): unknown[] {
  if (!Array.isArray(value)) return []
  const items: unknown[] = []
  for (let i = 0; i < value.length; i++) {
    if (Object.prototype.hasOwnProperty.call(value, i)) items.push(value[i])
  }
  return items
}

function modelId(value: unknown): string {
  return typeof value === 'string' && /^[a-zA-Z0-9_.:/+*@-]{1,256}$/.test(value) && !value.includes('://') ? value : ''
}

function timestamp(value: unknown): number | null {
  if (typeof value !== 'string' || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(value)) return null
  const milliseconds = Date.parse(value)
  return Number.isFinite(milliseconds) ? milliseconds : null
}

function endpointHost(value: unknown): string {
  if (typeof value !== 'string') return ''
  try {
    const url = new URL(value)
    return url.protocol === 'http:' || url.protocol === 'https:' ? url.host : ''
  } catch { return '' }
}

function normalize(raw: unknown) {
  const attempt = own(raw, 'last_attempt')
  return {
    state: oneOf(own(raw, 'state'), states, 'unknown'),
    source: own(raw, 'source') === 'upstream',
    host: endpointHost(own(raw, 'endpoint')),
    fetchedAt: timestamp(own(raw, 'fetched_at')),
    expiresAt: timestamp(own(raw, 'expires_at')),
    attempt: oneOf(own(attempt, 'status'), attempts, 'unknown'),
    attemptAt: timestamp(own(attempt, 'finished_at')),
    models: [...new Set(ownArray(own(raw, 'models')).map(modelId).filter(Boolean))],
    mappings: ownArray(own(raw, 'mappings')).flatMap(value => {
      const requested = modelId(own(value, 'requested'))
      if (!requested) return []
      return [{ requested, upstream: modelId(own(value, 'upstream')), status: oneOf(own(value, 'status'), statuses, 'unverifiable') }]
    }),
  }
}

const catalog = ref(normalize(null))
const now = ref(Date.now())
const busy = ref<'read' | 'sync' | null>(null)
const failure = ref<'readFailed' | 'syncFailed' | null>(null)
const fallback = ref(false)
const copyStatus = ref<'copied' | 'copyFailed' | null>(null)
const state = computed<GrokCatalogState>(() => {
  const { state, fetchedAt, expiresAt } = catalog.value
  if (state !== 'fresh') return state
  if (fetchedAt === null || expiresAt === null || fetchedAt > now.value || expiresAt < fetchedAt) return 'unknown'
  return now.value < expiresAt ? 'fresh' : 'stale'
})
function effectiveStatus(status: GrokCatalogMappingStatus): GrokCatalogMappingStatus {
  return state.value !== 'fresh' && (status === 'listed' || status === 'not_listed') ? 'unverifiable' : status
}
const missingCount = computed(() => catalog.value.mappings.filter(item => effectiveStatus(item.status) === 'not_listed').length)
const dateFormat = computed(() => new Intl.DateTimeFormat(locale.value, { dateStyle: 'medium', timeStyle: 'short' }))
const lastSuccess = computed(() => {
  const at = catalog.value.fetchedAt
  if (at === null || at > now.value) return ''
  const minutes = Math.floor((now.value - at) / 60_000)
  const format = new Intl.RelativeTimeFormat(locale.value, { numeric: 'auto' })
  return minutes < 60 ? format.format(-minutes, 'minute') : minutes < 1440 ? format.format(-Math.floor(minutes / 60), 'hour') : format.format(-Math.floor(minutes / 1440), 'day')
})

let generation = 0
let controller: AbortController | null = null
let timer: ReturnType<typeof setInterval> | undefined

async function load(sync: boolean) {
  const id = props.accountId
  if (busy.value || !Number.isSafeInteger(id) || id <= 0) return
  const current = ++generation
  const request = new AbortController()
  controller = request
  const active = () => current === generation && id === props.accountId
  failure.value = null
  copyStatus.value = null
  busy.value = sync ? 'sync' : 'read'
  try {
    let raw: unknown
    if (sync) {
      const reply = await accounts.syncUpstreamModels(id, request.signal)
      if (!active()) return
      fallback.value = own(reply, 'discovery_source') === 'configured_fallback'
      raw = own(reply, 'grok_model_diagnostics')
      // A successful sync can omit diagnostics if the server's reread failed.
      if (raw === undefined) {
        const details = await accounts.getById(id, request.signal)
        raw = own(details, 'grok_model_diagnostics')
      }
    } else {
      const details = await accounts.getById(id, request.signal)
      raw = own(details, 'grok_model_diagnostics')
    }
    if (active()) {
      now.value = Date.now()
      catalog.value = normalize(raw)
    }
  } catch {
    if (active()) failure.value = sync ? 'syncFailed' : 'readFailed'
  } finally {
    if (active()) {
      busy.value = null
      controller = null
    }
  }
}

async function copyModels() {
  const current = generation
  try {
    await navigator.clipboard.writeText(catalog.value.models.join('\n'))
    if (current === generation) copyStatus.value = 'copied'
  } catch {
    if (current === generation) copyStatus.value = 'copyFailed'
  }
}

watch(() => props.accountId, () => {
  ++generation
  controller?.abort()
  busy.value = null
  failure.value = null
  fallback.value = false
  copyStatus.value = null
  catalog.value = normalize(null)
  void load(false)
}, { flush: 'sync' })

onMounted(() => {
  void load(false)
  timer = setInterval(() => { now.value = Date.now() }, 15_000)
})
onBeforeUnmount(() => {
  ++generation
  controller?.abort()
  clearInterval(timer)
})
</script>
