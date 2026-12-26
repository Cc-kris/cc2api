<template>
  <div v-if="enabled && normalizedIp" class="mt-0.5 flex flex-wrap items-center gap-1 text-[11px] leading-4">
    <span
      v-if="isPrivate"
      data-testid="ip-geo-private"
      class="inline-flex items-center rounded bg-gray-100 px-1.5 py-0.5 text-gray-600 dark:bg-dark-700 dark:text-gray-300"
    >
      {{ t('admin.usage.ipGeo.privateAddress') }}
    </span>

    <template v-else-if="status === 'success' && geoLabel">
      <a
        data-testid="ip-geo-label"
        :href="detailUrl"
        target="_blank"
        rel="noopener noreferrer"
        class="max-w-[200px] truncate text-primary-700 underline decoration-dotted underline-offset-2 hover:text-primary-800 dark:text-primary-300 dark:hover:text-primary-200"
        :title="geoTitle"
      >
        {{ geoLabel }}
      </a>
      <button
        type="button"
        data-testid="ip-geo-refresh"
        class="text-gray-400 transition-colors hover:text-gray-700 dark:text-gray-500 dark:hover:text-gray-200"
        :title="t('admin.usage.ipGeo.refresh')"
        :aria-label="t('admin.usage.ipGeo.refresh')"
        @click="fetchGeo(true)"
      >
        ↻
      </button>
    </template>

    <template v-else-if="status === 'loading'">
      <span data-testid="ip-geo-loading" class="text-gray-500 dark:text-gray-400">
        {{ t('admin.usage.ipGeo.loading') }}
      </span>
    </template>

    <template v-else-if="status === 'error'">
      <span data-testid="ip-geo-error" class="text-rose-600 dark:text-rose-400">
        {{ t('admin.usage.ipGeo.failed') }}
      </span>
      <button
        type="button"
        data-testid="ip-geo-retry"
        class="text-primary-700 underline decoration-dotted hover:text-primary-800 dark:text-primary-300"
        @click="fetchGeo(true)"
      >
        {{ t('common.retry') }}
      </button>
    </template>

    <button
      v-else
      type="button"
      data-testid="ip-geo-fetch"
      class="text-primary-700 underline decoration-dotted hover:text-primary-800 dark:text-primary-300 dark:hover:text-primary-200"
      @click="fetchGeo(false)"
    >
      {{ t('admin.usage.ipGeo.fetch') }}
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  getCachedIpGeo,
  getIpGeoDetailUrl,
  ipGeoCacheVersion,
  isPrivateIp,
  lookupIpGeo,
  type IpGeoData,
  type IpGeoStatus,
} from '@/utils/ipGeoLookup'

const props = withDefaults(
  defineProps<{
    ip?: string | null
    enabled?: boolean
  }>(),
  {
    ip: '',
    enabled: false,
  },
)

const { t } = useI18n()

const normalizedIp = computed(() => (props.ip ?? '').trim())
const isPrivate = computed(() => (normalizedIp.value ? isPrivateIp(normalizedIp.value) : false))
const detailUrl = computed(() => (normalizedIp.value ? getIpGeoDetailUrl(normalizedIp.value) : '#'))

const status = ref<IpGeoStatus>('idle')
const geoData = ref<IpGeoData | null>(null)
let reqSeq = 0

const geoLabel = computed(() => geoData.value?.label || '')
const geoTitle = computed(() => {
  if (!geoData.value) return ''
  const parts = [geoData.value.label, geoData.value.organization].filter(Boolean)
  return parts.join(' — ')
})

function syncFromCache() {
  if (!props.enabled || !normalizedIp.value) {
    status.value = 'idle'
    geoData.value = null
    return
  }
  if (isPrivate.value) {
    status.value = 'private'
    geoData.value = null
    return
  }
  const cached = getCachedIpGeo(normalizedIp.value)
  if (cached) {
    geoData.value = cached
    status.value = 'success'
  } else if (status.value !== 'loading' && status.value !== 'error') {
    geoData.value = null
    status.value = 'idle'
  }
}

watch(
  [() => props.enabled, normalizedIp],
  () => {
    ++reqSeq
    status.value = 'idle'
    geoData.value = null
    syncFromCache()
  },
  { immediate: true },
)

watch(ipGeoCacheVersion, () => {
  syncFromCache()
})

onBeforeUnmount(() => {
  ++reqSeq
})

async function fetchGeo(force: boolean) {
  const requestedIp = normalizedIp.value
  if (!props.enabled || !requestedIp || isPrivate.value || status.value === 'loading') {
    return
  }
  const seq = ++reqSeq
  status.value = 'loading'
  const res = await lookupIpGeo(requestedIp, { force })
  if (seq !== reqSeq || !props.enabled || normalizedIp.value !== requestedIp) return
  if (res.status === 'private') {
    status.value = 'private'
    geoData.value = null
  } else if (res.status === 'success' && res.data) {
    geoData.value = res.data
    status.value = 'success'
  } else {
    status.value = 'error'
  }
}
</script>
