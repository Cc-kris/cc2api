<template>
  <div class="mt-4 rounded-lg border border-gray-200 p-4 dark:border-dark-700">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div>
        <h4 class="text-sm font-semibold text-gray-900 dark:text-white">
          {{ t('admin.backup.archive.title') }}
        </h4>
        <p class="mt-0.5 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.backup.archive.description') }}
        </p>
      </div>
      <label class="inline-flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
        <input
          data-testid="archive-enabled-checkbox"
          type="checkbox"
          :checked="config.enabled"
          @change="updateEnabled(($event.target as HTMLInputElement).checked)"
        />
        <span>{{ t('admin.backup.archive.enabled') }}</span>
      </label>
    </div>

    <div v-if="config.enabled" class="mt-4 space-y-4">
      <div class="grid grid-cols-1 gap-3 md:grid-cols-2">
        <div>
          <label class="mb-1 block text-xs font-medium text-gray-600 dark:text-gray-400">
            {{ t('admin.backup.archive.retainCount') }}
          </label>
          <input
            data-testid="archive-retain-count-input"
            type="number"
            min="0"
            step="1"
            class="input w-full"
            :value="config.retain_count"
            @input="updateRetainCount(($event.target as HTMLInputElement).value)"
          />
          <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">
            {{ t('admin.backup.archive.retainCountHint') }}
          </p>
        </div>

        <div class="flex items-start pt-5">
          <label class="inline-flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300">
            <input
              data-testid="archive-month-end-checkbox"
              type="checkbox"
              :checked="config.include_month_end"
              @change="updateIncludeMonthEnd(($event.target as HTMLInputElement).checked)"
            />
            <span>{{ t('admin.backup.archive.includeMonthEnd') }}</span>
          </label>
        </div>
      </div>

      <div>
        <label class="mb-2 block text-xs font-medium text-gray-600 dark:text-gray-400">
          {{ t('admin.backup.archive.daysLabel') }}
        </label>
        <div class="grid grid-cols-7 gap-1.5 sm:grid-cols-11">
          <button
            v-for="day in ALL_DAYS"
            :key="day"
            type="button"
            :data-testid="`archive-day-${day}`"
            class="rounded border px-2 py-1 text-xs font-medium transition-colors"
            :class="config.days.includes(day)
              ? 'border-primary-500 bg-primary-50 text-primary-700 dark:border-primary-400 dark:bg-primary-900/30 dark:text-primary-200'
              : 'border-gray-200 bg-white text-gray-600 hover:bg-gray-50 dark:border-dark-600 dark:bg-dark-800 dark:text-gray-300 dark:hover:bg-dark-700'"
            :aria-pressed="config.days.includes(day)"
            @click="toggleDay(day)"
          >
            {{ day }}
          </button>
        </div>
        <p class="mt-1.5 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.backup.archive.daysHint') }}
        </p>
        <p
          v-if="hasNoTargetDates"
          data-testid="archive-no-dates-warning"
          role="alert"
          class="mt-1 text-xs text-amber-600 dark:text-amber-400"
        >
          {{ t('admin.backup.archive.selectAtLeastOneDate') }}
        </p>
      </div>
    </div>

    <p v-else class="mt-2 text-xs text-gray-500 dark:text-gray-400">
      {{ t('admin.backup.archive.disabledPreserveHint') }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { BackupMonthlyArchiveConfig } from '@/api/admin/backup'

const ALL_DAYS = Array.from({ length: 31 }, (_, i) => i + 1)

const props = defineProps<{
  modelValue: BackupMonthlyArchiveConfig
}>()

const emit = defineEmits<{
  (event: 'update:modelValue', value: BackupMonthlyArchiveConfig): void
}>()

const { t } = useI18n()

const config = computed<BackupMonthlyArchiveConfig>(() => ({
  enabled: Boolean(props.modelValue?.enabled),
  days: Array.isArray(props.modelValue?.days) ? props.modelValue.days : [1],
  include_month_end: Boolean(props.modelValue?.include_month_end),
  retain_count:
    typeof props.modelValue?.retain_count === 'number' && Number.isFinite(props.modelValue.retain_count)
      ? props.modelValue.retain_count
      : 12,
}))

const hasNoTargetDates = computed(
  () => config.value.enabled && config.value.days.length === 0 && !config.value.include_month_end,
)

function emitNext(patch: Partial<BackupMonthlyArchiveConfig>) {
  emit('update:modelValue', {
    ...config.value,
    ...patch,
  })
}

function updateEnabled(enabled: boolean) {
  emitNext({ enabled })
}

function updateIncludeMonthEnd(include_month_end: boolean) {
  emitNext({ include_month_end })
}

function updateRetainCount(raw: string) {
  if (raw === '') {
    emitNext({ retain_count: 0 })
    return
  }
  const parsed = Number(raw)
  if (!Number.isFinite(parsed) || parsed < 0) return
  emitNext({ retain_count: Math.floor(parsed) })
}

function toggleDay(day: number) {
  const next = config.value.days.includes(day)
    ? config.value.days.filter((d) => d !== day)
    : [...config.value.days, day].sort((a, b) => a - b)
  emitNext({ days: next })
}
</script>
