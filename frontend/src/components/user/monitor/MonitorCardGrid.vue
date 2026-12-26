<template>
  <div>
    <div
      v-if="loading && items.length === 0"
      class="grid gap-5 grid-cols-1 md:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4"
    >
      <div
        v-for="i in 6"
        :key="i"
        class="p-5 rounded-2xl min-h-[280px] bg-white/70 dark:bg-dark-800/60 border border-gray-200/80 dark:border-dark-700/70 animate-pulse"
      >
        <div class="flex items-start gap-3">
          <div class="w-9 h-9 rounded-xl bg-gray-200 dark:bg-dark-700"></div>
          <div class="flex-1 space-y-2">
            <div class="h-4 w-2/3 rounded bg-gray-200 dark:bg-dark-700"></div>
            <div class="h-3 w-1/2 rounded bg-gray-200 dark:bg-dark-700"></div>
          </div>
          <div class="h-6 w-16 rounded-full bg-gray-200 dark:bg-dark-700"></div>
        </div>
        <div class="mt-5 grid grid-cols-2 gap-2">
          <div class="h-16 rounded-xl bg-gray-100 dark:bg-dark-900/40"></div>
          <div class="h-16 rounded-xl bg-gray-100 dark:bg-dark-900/40"></div>
        </div>
        <div class="mt-6 h-5 w-full rounded bg-gray-100 dark:bg-dark-900/40"></div>
      </div>
    </div>

    <EmptyState
      v-else-if="items.length === 0"
      :title="t('channelStatus.empty.title')"
      :description="t('channelStatus.empty.description')"
    />

    <div
      v-else
      class="grid gap-5 grid-cols-1 md:grid-cols-2 xl:grid-cols-3 2xl:grid-cols-4"
    >
      <MonitorCard
        v-for="entry in cardViews"
        :key="entry.item.id"
        :item="entry.item"
        :window="window"
        :availability-value="entry.availability.availabilityPct"
        :availability-unknown="entry.availability.fromHealthWindow && !entry.availability.isKnown"
        :availability-sample-hint="entry.availability.sampleHint"
        :countdown-seconds="countdownSeconds"
        @click="emit('cardClick', entry.item)"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UserMonitorView, UserMonitorDetail } from '@/api/channelMonitor'
import {
  findHealthWindow,
  useChannelMonitorFormat,
} from '@/composables/useChannelMonitorFormat'
import EmptyState from '@/components/common/EmptyState.vue'
import MonitorCard from './MonitorCard.vue'

const props = defineProps<{
  items: UserMonitorView[]
  window: '7d' | '15d' | '30d'
  countdownSeconds: number
  loading: boolean
  detailCache: Record<number, UserMonitorDetail>
}>()

const emit = defineEmits<{
  (e: 'cardClick', item: UserMonitorView): void
}>()

const { t } = useI18n()
const { resolveHealthWindow } = useChannelMonitorFormat()

const windowDays = computed(() => (props.window === '7d' ? 7 : props.window === '15d' ? 15 : 30))

function resolveAvailability(item: UserMonitorView) {
  const days = windowDays.value
  if (findHealthWindow(item.health_windows, days)) {
    return resolveHealthWindow(item.health_windows, days, days === 7 ? item.availability_7d : null)
  }
  const detail = props.detailCache[item.id]
  const primary = detail?.models.find((m) => m.model === item.primary_model)
  const legacy = days === 7
    ? (primary?.availability_7d ?? item.availability_7d)
    : primary
      ? (days === 15 ? primary.availability_15d : primary.availability_30d)
      : null
  if (findHealthWindow(primary?.health_windows, days)) {
    return resolveHealthWindow(primary?.health_windows, days, legacy)
  }
  return resolveHealthWindow(undefined, days, legacy)
}

const cardViews = computed(() =>
  props.items.map((item) => ({
    item,
    availability: resolveAvailability(item),
  })),
)
</script>
