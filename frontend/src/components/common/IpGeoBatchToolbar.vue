<template>
  <div v-if="enabled" class="inline-flex items-center gap-2">
    <button
      type="button"
      data-testid="ip-geo-batch-btn"
      class="btn btn-secondary btn-sm whitespace-nowrap"
      :disabled="loading || uniquePublicCount === 0"
      :title="t('admin.usage.ipGeo.batchHint')"
      @click="handleBatchLookup"
    >
      {{ loading ? t('admin.usage.ipGeo.batchLoading') : t('admin.usage.ipGeo.batchFetch') }}
    </button>
    <span v-if="summaryText" data-testid="ip-geo-batch-summary" class="text-xs text-gray-500 dark:text-gray-400">
      {{ summaryText }}
    </span>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { batchLookupIpGeo, isPrivateIp } from '@/utils/ipGeoLookup'

const props = withDefaults(
  defineProps<{
    ips: Array<string | null | undefined>
    enabled?: boolean
  }>(),
  {
    enabled: false,
  },
)

const emit = defineEmits<{
  (event: 'completed', summary: { succeeded: number; failed: number; skippedPrivate: number }): void
}>()

const { t } = useI18n()
const loading = ref(false)
const summaryText = ref('')

const uniqueIps = computed(() => {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of props.ips) {
    const ip = raw?.trim()
    if (!ip) continue
    const key = ip.toLowerCase()
    if (seen.has(key)) continue
    seen.add(key)
    out.push(ip)
  }
  return out
})

const uniquePublicCount = computed(() => uniqueIps.value.filter((ip) => !isPrivateIp(ip)).length)

async function handleBatchLookup() {
  if (!props.enabled || loading.value || uniquePublicCount.value === 0) return
  loading.value = true
  summaryText.value = ''
  try {
    const result = await batchLookupIpGeo(uniqueIps.value)
    if (result.failed > 0) {
      summaryText.value = t('admin.usage.ipGeo.batchPartialFailed', {
        succeeded: result.succeeded,
        failed: result.failed,
      })
    } else {
      summaryText.value = t('admin.usage.ipGeo.batchDone', {
        succeeded: result.succeeded,
      })
    }
    emit('completed', {
      succeeded: result.succeeded,
      failed: result.failed,
      skippedPrivate: result.skippedPrivate,
    })
  } finally {
    loading.value = false
  }
}
</script>
