<template>
  <fieldset class="min-w-0 border-t border-gray-200 pt-4 dark:border-dark-600" data-testid="grok-model-editor">
    <legend class="input-label">{{ t(`${ns}.modelRestriction`) }}</legend>
    <div class="mb-3 grid grid-cols-2 gap-2">
      <button
        v-for="option in modes" :key="option" type="button"
        :aria-pressed="mode === option" :aria-controls="`${id}-${option}`" :data-testid="`grok-mode-${option}`"
        class="btn btn-secondary min-h-11 min-w-0 whitespace-normal focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-500"
        :class="mode === option ? 'border-primary-600 bg-primary-50 text-primary-800 dark:border-primary-400 dark:bg-primary-900/30 dark:text-primary-200' : ''"
        @click="mode = option"
      >{{ t(`${ns}.${option === 'whitelist' ? 'modelWhitelist' : 'modelMapping'}`) }}</button>
    </div>

    <div v-show="mode === 'whitelist'" :id="`${id}-whitelist`" class="min-w-0" data-testid="grok-whitelist-panel">
      <ModelWhitelistSelector
        v-model="allowed"
        platform="grok"
        :account-id="accountId > 0 ? accountId : undefined"
        @synced="emit('synced', $event)"
      />
      <p class="text-xs text-gray-600 dark:text-gray-300">
        {{ t(`${ns}.selectedModels`, { count: allowed.length }) }}
        <span v-if="!allowed.length && !rows.length">{{ t(`${ns}.supportsAllModels`) }}</span>
      </p>
    </div>

    <div v-show="mode === 'mapping'" :id="`${id}-mapping`" class="min-w-0 space-y-3">
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ t(`${ns}.mapRequestModels`) }}</p>
      <fieldset v-for="(row, index) in rows" :key="rowKey(row)" class="min-w-0 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="grok-mapping-row">
        <legend class="px-1 text-sm font-medium">{{ t(`${ns}.grokMappingEditor.row`, { number: index + 1 }) }}</legend>
        <div class="grid min-w-0 items-end gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]">
          <div class="min-w-0">
            <label :for="`${rowKey(row)}-from`" class="input-label">{{ t(`${ns}.requestModel`) }}</label>
            <input :id="`${rowKey(row)}-from`" v-model="row.from" type="text" class="input min-h-11 w-full min-w-0" spellcheck="false" />
          </div>
          <div class="min-w-0">
            <label :for="`${rowKey(row)}-to`" class="input-label">{{ t(`${ns}.actualModel`) }}</label>
            <input :id="`${rowKey(row)}-to`" v-model="row.to" type="text" class="input min-h-11 w-full min-w-0" spellcheck="false" />
          </div>
          <button type="button" class="btn btn-secondary min-h-11 min-w-11 justify-self-start text-red-700 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-500 dark:text-red-300" :aria-label="t(`${ns}.grokMappingEditor.remove`, { number: index + 1 })" data-testid="grok-remove-mapping" @click="removeRow(index)">
            <Icon name="trash" size="sm" aria-hidden="true" />
          </button>
        </div>
      </fieldset>
      <div class="flex flex-wrap gap-2">
        <button ref="addButton" type="button" class="btn btn-secondary min-h-11 whitespace-normal" data-testid="grok-add-mapping" @click="addRow">{{ t(`${ns}.addMapping`) }}</button>
        <button v-if="accountId > 0" type="button" class="btn btn-secondary min-h-11 whitespace-normal aria-disabled:opacity-60" :aria-disabled="pending" data-testid="grok-add-upstream-mappings" @click="fetchMappings">
          {{ t(`${ns}.grokMappingEditor.addUpstream`) }}<Icon v-if="pending" name="refresh" size="sm" class="ml-2 animate-spin" aria-hidden="true" />
        </button>
      </div>
      <p class="text-sm text-gray-600 dark:text-gray-300" role="status">{{ notice ? t(`${ns}.${notice}`) : '' }}</p>
      <div v-if="presets.length" class="flex flex-wrap gap-2">
        <button v-for="preset in presets" :key="preset.from" type="button" :class="['min-h-11 max-w-full break-all rounded-lg px-3 text-xs', preset.color]" @click="addPreset(preset)">+ {{ preset.label }}</button>
      </div>
    </div>
  </fieldset>
</template>

<script setup lang="ts">
import { nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { SyncUpstreamModelsResult } from '@/api/admin/accounts'
import Icon from '@/components/icons/Icon.vue'
import ModelWhitelistSelector from './ModelWhitelistSelector.vue'

interface Mapping { from: string; to: string }
interface Preset extends Mapping { label: string; color: string }
const props = defineProps<{ accountId: number; requestVersion: number; presets: Preset[] }>()
const emit = defineEmits<{
  synced: [payload: { accountId: number; result: SyncUpstreamModelsResult }]
}>()
const modes = ['whitelist', 'mapping'] as const
const mode = defineModel<(typeof modes)[number]>('mode', { required: true })
const allowed = defineModel<string[]>('allowed', { required: true })
const rows = defineModel<Mapping[]>('rows', { required: true })
const { t } = useI18n()
const ns = 'admin.accounts'
const id = useId()
const ids = new WeakMap<Mapping, string>()
let nextId = 0
const addButton = ref<HTMLButtonElement | null>(null)
const pending = ref(false)
const notice = ref<string>()
let generation = 0

function rowKey(row: Mapping) {
  let key = ids.get(row)
  if (!key) {
    key = `${id}-row-${++nextId}`
    ids.set(row, key)
  }
  return key
}

async function focusRow(index: number) {
  await nextTick()
  if (mode.value !== 'mapping') return
  const row = rows.value[index]
  if (row) document.getElementById(`${rowKey(row)}-from`)?.focus()
  else addButton.value?.focus()
}

function addRow() {
  const index = rows.value.length
  rows.value = [...rows.value, { from: '', to: '' }]
  void focusRow(index)
}

function removeRow(index: number) {
  const next = rows.value.filter((_, i) => i !== index)
  rows.value = next
  void focusRow(Math.min(index, next.length - 1))
}

function addPreset(preset: Preset) {
  if (rows.value.some(row => row.from === preset.from)) return
  rows.value = [...rows.value, { from: preset.from, to: preset.to }]
}

function invalidate() {
  ++generation
  pending.value = false
  notice.value = undefined
}

watch([mode, () => props.accountId, () => props.requestVersion], invalidate, { flush: 'sync' })
onBeforeUnmount(invalidate)

async function fetchMappings() {
  const accountId = props.accountId
  if (pending.value || accountId <= 0 || mode.value !== 'mapping') return
  const request = ++generation
  const existing = new Set(rows.value.map(row => row.from.trim()))
  pending.value = true
  notice.value = undefined
  try {
    const models = await adminAPI.accounts.fetchUpstreamModels(accountId)
    if (request !== generation) return
    for (const row of rows.value) existing.add(row.from.trim())
    const additions: Mapping[] = []
    for (const model of models) {
      const value = typeof model.id === 'string' ? model.id.trim() : ''
      if (!value || existing.has(value)) continue
      existing.add(value)
      additions.push({ from: value, to: value })
    }
    if (additions.length) rows.value = [...rows.value, ...additions]
    notice.value = additions.length ? 'grokMappingEditor.added' : 'grokMappingEditor.noChanges'
  } catch {
    if (request === generation) notice.value = 'grokMappingEditor.failed'
  } finally {
    if (request === generation) pending.value = false
  }
}
</script>
