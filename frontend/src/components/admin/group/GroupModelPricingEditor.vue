<template>
  <section class="mt-3 min-w-0 space-y-3" :aria-labelledby="`${id}-title`" data-testid="group-model-pricing">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h3 :id="`${id}-title`" class="input-label mb-0">{{ t('admin.channels.form.modelPricing') }}</h3>
      <button
        type="button"
        class="btn btn-secondary btn-sm whitespace-normal"
        :disabled="!inspection.structured"
        @click="rawMode = !showRaw"
      >
        {{ t(showRaw ? 'admin.channels.form.modelPricing' : 'admin.groups.form.modelPricingJson') }}
      </button>
    </div>
    <p :id="`${id}-hint`" class="input-hint">{{ t('admin.groups.form.modelPricingHint') }}</p>
    <p v-if="inspection.error" :id="`${id}-error`" role="alert" class="break-words text-sm text-red-600 dark:text-red-400">
      {{ inspection.error }}
    </p>

    <div v-if="showRaw">
      <p v-if="!inspection.structured && !inspection.error" role="status" class="mb-2 text-sm text-amber-700 dark:text-amber-400">
        {{ t('common.warning') }}: {{ t('admin.channels.form.modelPricing') }} — {{ t('common.notAvailable') }}.
        {{ t('admin.groups.form.modelPricingJson') }}
      </p>
      <label :for="`${id}-raw`" class="input-label">{{ t('admin.groups.form.modelPricingJson') }}</label>
      <textarea
        :id="`${id}-raw`"
        :value="modelValue"
        :aria-invalid="!!inspection.error"
        :aria-describedby="inspection.error ? `${id}-error ${id}-hint` : `${id}-hint`"
        class="input w-full min-w-0 font-mono text-xs"
        rows="6"
        spellcheck="false"
        @input="updateRaw"
      />
    </div>

    <template v-else>
      <p v-if="nameError" role="alert" class="break-words text-sm text-red-600 dark:text-red-400">{{ nameError }}</p>
      <div class="flex flex-wrap items-end gap-2">
        <label class="min-w-0 flex-1 text-sm">
          {{ t('admin.groups.form.reasoningEffortModel') }}
          <input v-model="newModel" class="input mt-1 w-full min-w-0" data-testid="new-model" @keydown.enter.prevent="addModel" />
        </label>
        <button type="button" class="btn btn-secondary btn-sm" :disabled="!newModel.trim()" data-testid="add-model" @click="addModel">
          {{ t('common.add') }}
        </button>
      </div>
      <p v-if="!models.length" class="input-hint">{{ t('admin.channels.form.noPricingRules') }}</p>

      <div v-for="[model, entry] in models" :key="model" class="min-w-0 space-y-3 rounded-lg border border-gray-200 p-3 dark:border-dark-600" data-testid="model-rule">
        <div class="flex flex-wrap items-end gap-2">
          <label class="min-w-0 flex-1 text-sm">
            {{ t('admin.groups.form.reasoningEffortModel') }}
            <input :value="model" class="input mt-1 w-full min-w-0" data-testid="model-name" @keydown.enter.prevent="($event.target as HTMLInputElement).blur()" @change="renameModel(model, $event)" />
          </label>
          <button type="button" class="btn btn-secondary btn-sm" data-testid="delete-model" @click="deleteModel(model)">
            {{ t('common.delete') }}
          </button>
        </div>
        <fieldset :class="gridClass">
          <legend class="mb-1 text-sm">{{ t('admin.channels.form.defaultPrices') }} ($/token)</legend>
          <label v-for="[key, label] in priceFields" :key="key" class="min-w-0 text-sm">
            {{ t(`admin.channels.form.${label}`) }}
            <input :value="entry[key] ?? ''" :name="key" class="input mt-1 w-full min-w-0" inputmode="decimal"
              @input="updateModel(model, withField(entry, key, textValue($event)))" />
          </label>
        </fieldset>
        <fieldset :class="gridClass">
          <legend class="mb-1 text-sm">{{ t('admin.channels.reasoningEffortMultipliers') }}</legend>
          <label v-for="[key, label] in effortFields" :key="key" class="min-w-0 text-sm">
            {{ t(`admin.channels.${label}`) }}
            <input :value="record(entry.reasoning_effort_multipliers)?.[key] ?? ''" :name="`effort-${key}`" class="input mt-1 w-full min-w-0" inputmode="decimal"
              @input="updateEffort(model, entry, key, textValue($event))" />
          </label>
        </fieldset>
        <p class="input-hint">{{ t('admin.channels.reasoningEffortMultipliersHint') }}</p>
        <fieldset class="min-w-0 space-y-2">
          <legend class="mb-1 text-sm">{{ t('admin.channels.form.intervals') }}</legend>
          <div v-for="(interval, index) in intervals(entry)" :key="index" class="rounded border border-gray-200 p-2 dark:border-dark-600" data-testid="pricing-interval">
            <div :class="gridClass">
              <label v-for="[key, label] in tokenFields" :key="key" class="min-w-0 text-sm">
                {{ t(label) }}
                <input :value="interval[key] ?? (key === 'min_tokens' ? 0 : '')" :name="key" class="input mt-1 w-full min-w-0" inputmode="numeric"
                  :placeholder="key === 'max_tokens' ? '∞' : undefined"
                  @input="patchInterval(model, entry, index, key, intervalBound(textValue($event), key))" />
              </label>
              <label v-for="[key, label] in priceFields" :key="key" class="min-w-0 text-sm">
                {{ t(`admin.channels.form.${label}`) }} ($/token)
                <input :value="interval[key] ?? ''" :name="key" class="input mt-1 w-full min-w-0" inputmode="decimal"
                  @input="patchInterval(model, entry, index, key, textValue($event))" />
              </label>
            </div>
            <button type="button" class="btn btn-secondary btn-sm mt-2" data-testid="delete-interval" @click="deleteInterval(model, entry, index)">
              {{ t('common.delete') }}
            </button>
          </div>
          <button type="button" class="btn btn-secondary btn-sm whitespace-normal" data-testid="add-interval" @click="addInterval(model, entry)">
            {{ t('admin.channels.form.addInterval') }}
          </button>
        </fieldset>
      </div>
    </template>
  </section>
</template>

<script lang="ts">
import type { GroupModelPricing } from '@/types'

type JsonRecord = Record<string, unknown>
type Translate = (key: string, named?: Record<string, string | number>) => string
interface Inspection {
  pricing?: JsonRecord
  structured: boolean
  error?: string
}

const priceFields = [
  ['input', 'inputPrice'], ['output', 'outputPrice'], ['cache_read', 'cacheReadPrice'],
] as const
const effortFields = [
  ['low', 'reasoningEffortLow'], ['medium', 'reasoningEffortMedium'], ['high', 'reasoningEffortHigh'],
  ['xhigh', 'reasoningEffortXhigh'], ['max', 'reasoningEffortMax'],
] as const
const tokenFields = [['min_tokens', 'admin.users.attributes.min'], ['max_tokens', 'admin.users.attributes.max']] as const
const priceKeys = priceFields.map(([key]) => key)
const decimalMultiplier = /^(?:\d+\.?\d*|\.\d+)$/
const decimalPrice = /^[+-]?(?:\d(?:_?\d)*(?:\.(?:\d(?:_?\d)*)?)?|\.\d(?:_?\d)*)(?:[eE][+-]?\d(?:_?\d)*)?$/
const hexPrice = /^([+-]?)0[xX]_?([a-f\d](?:_?[a-f\d])*(?:\.(?:[a-f\d](?:_?[a-f\d])*)?)?|\.[a-f\d](?:_?[a-f\d])*)[pP]([+-]?\d(?:_?\d)*)$/i
const jsonTokens = /"(?:[^"\\]|\\[\s\S])*"|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?/g
const goMaxInt = 9223372036854775807n

function record(value: unknown): JsonRecord | undefined {
  return value !== null && typeof value === 'object' && !Array.isArray(value) ? value as JsonRecord : undefined
}

// Compare the decimal value, not the formatting: e.g. 1e-3 and 0.001 are equivalent.
function numberSignature(text: string): string {
  const [mantissa, exponent = '0'] = text.toLowerCase().split('e')
  const [whole, fraction = ''] = mantissa.split('.')
  const digits = (whole.replace('-', '') + fraction).replace(/^0+/, '')
  const significant = digits.replace(/0+$/, '')
  if (!significant) return '0'
  return `${whole.startsWith('-') ? '-' : ''}${significant}e${Number(exponent) - fraction.length + digits.length - significant.length}`
}

function unsafeNumber(raw: string): string | undefined {
  // The JSON parser checks syntax first. Skip quoted strings: group prices and multipliers live there.
  for (const [token] of raw.matchAll(jsonTokens)) {
    if (token.startsWith('"')) continue
    const number = Number(token)
    if (!Number.isFinite(number) || numberSignature(token) !== numberSignature(String(number))) return token
  }
}

function validPrice(value: unknown): boolean {
  if (value === undefined || value === null || value === '') return true
  if (typeof value !== 'string') return false
  if (decimalPrice.test(value)) {
    const number = Number(value.replace(/_/g, ''))
    return Number.isFinite(number) && number >= 0
  }
  // Go's strconv.ParseFloat also accepts hexadecimal floating-point strings in legacy JSON.
  const hex = hexPrice.exec(value)
  if (!hex) return false
  const [whole, fraction = ''] = hex[2].replace(/_/g, '').split('.')
  const digits = whole + fraction
  const leadingZeros = digits.match(/^0*/)?.[0].length ?? 0
  const prefix = digits.slice(leadingZeros, leadingZeros + 15)
  if (!prefix) return true
  const exponent = Number(hex[3].replace(/_/g, '')) + 4 * (whole.length - leadingZeros - 1)
  const number = (parseInt(prefix, 16) / 16 ** (prefix.length - 1)) * 2 ** exponent
  return Number.isFinite(number) && (hex[1] !== '-' || number === 0)
}

function goInt(value: unknown): value is number {
  return typeof value === 'number' && Number.isInteger(value) && Math.abs(value) < 1e19 &&
    BigInt(String(value)) >= -goMaxInt - 1n && BigInt(String(value)) <= goMaxInt
}

// Go's JSON decoder also matches case-folded fields. Keep them in Raw rather than adding a
// second, conflicting spelling when a structured field is changed.
function readFields(source: JsonRecord, keys: readonly string[], onAlias: () => void): JsonRecord {
  const fields: JsonRecord = {}
  for (const [key, value] of Object.entries(source)) {
    const canonical = key.toLowerCase()
    if (!keys.includes(canonical)) continue
    if (key !== canonical) onAlias()
    // Null does not overwrite a string or integer in Go. It can clear pointer/map/slice fields.
    if (value === null && (canonical === 'min_tokens' || priceKeys.some(price => price === canonical))) continue
    fields[canonical] = value
  }
  return fields
}

function inspectPricing(raw: string, t: Translate): Inspection {
  let parsed: unknown
  try {
    parsed = raw.trim() ? JSON.parse(raw) : {}
  } catch {
    return { structured: false, error: t('admin.channelMonitor.advanced.bodyJsonError') }
  }
  const pricing = record(parsed)
  if (!pricing) return { structured: false, error: t('admin.channelMonitor.advanced.bodyJsonObjectError') }
  const unsafe = unsafeNumber(raw)
  if (unsafe) {
    return { structured: false, error: t('admin.users.platformQuota.invalidNumber', { fields: unsafe }) }
  }

  // Track representability separately from validity; legacy null entries are legal as Go
  // zero-value structs, but there is no structured control that edits a null rule itself.
  let structured = true
  let error: string | undefined
  const onAlias = () => { structured = false }
  for (const [model, rule] of Object.entries(pricing)) {
    const start = (message: string) => { error ??= `${model || t('admin.groups.form.reasoningEffortModel')}: ${message}` }
    if (!model.trim()) start(t('admin.groups.nameRequired'))
    const entry = record(rule)
    if (!entry) {
      structured = false
      if (rule !== null) start(t('admin.channelMonitor.advanced.bodyJsonObjectError'))
      continue
    }
    const fields = readFields(entry, [...priceKeys, 'reasoning_effort_multipliers', 'intervals'], onAlias)
    const multipliers = record(fields.reasoning_effort_multipliers)
    if ((fields.reasoning_effort_multipliers != null && !multipliers) || Object.entries(multipliers ?? {}).some(([key, value]) =>
      !effortFields.some(([allowed]) => allowed === key) || typeof value !== 'string' ||
      !decimalMultiplier.test(value) || !Number.isFinite(Number(value)) || !(Number(value) > 0))) {
      start(t('admin.channels.reasoningEffortMultiplierInvalid'))
    }
    if ((fields.reasoning_effort_multipliers != null && !multipliers) ||
        Object.entries(multipliers ?? {}).some(([key, value]) => !effortFields.some(([allowed]) => allowed === key) || typeof value !== 'string')) {
      structured = false
    }
    const checkPrices = (prices: JsonRecord) => {
      for (const key of priceKeys) {
        const price = prices[key]
        if (price != null && typeof price !== 'string') structured = false
        if (!validPrice(price)) start(t('admin.groups.videoPricing.modelPriceInvalid'))
      }
    }
    checkPrices(fields)

    if (fields.intervals != null && !Array.isArray(fields.intervals)) {
      structured = false
      start(t('admin.channelMonitor.advanced.bodyJsonObjectError'))
      continue
    }
    const ranges: { index: number; min: number; max: number | null }[] = []
    const items = Array.isArray(fields.intervals) ? fields.intervals : []
    items.forEach((item, i) => {
      const index = i + 1
      const interval = record(item)
      if (!interval) {
        structured = false
        if (item === null) ranges.push({ index, min: 0, max: null })
        else start(t('admin.channelMonitor.advanced.bodyJsonObjectError'))
        return
      }
      const row = readFields(interval, [...priceKeys, 'min_tokens', 'max_tokens'], onAlias)
      checkPrices(row)
      const min = row.min_tokens ?? 0
      const max = row.max_tokens ?? null
      if (!(typeof min === 'number' || typeof min === 'string') || !(max == null || typeof max === 'number' || typeof max === 'string')) structured = false
      const intervalError = (key: string, named: Record<string, string | number> = {}) => start(t(`admin.channels.intervalValidation.${key}`, { index, ...named }))
      if (!goInt(min)) intervalError('invalidMin')
      else if (min < 0) intervalError('negativeMin', { value: min })
      else if (max !== null && !goInt(max)) intervalError('invalidMax')
      else if (max !== null && max <= 0) intervalError('maxPositive', { value: max })
      else if (max !== null && max <= min) intervalError('maxGreaterThanMin', { max, min })
      else ranges.push({ index, min, max })
    })
    // Sorting the bounds for validation must not reorder the user's interval payload.
    ranges.sort((a, b) => a.min - b.min)
    for (let i = 1; i < ranges.length; i++) {
      const previous = ranges[i - 1]
      const current = ranges[i]
      if (previous.max === null) {
        start(t('admin.channels.intervalValidation.unboundedLast', { index: previous.index }))
      } else if (previous.max > current.min) {
        start(t('admin.channels.intervalValidation.overlap', {
          previousIndex: previous.index, currentIndex: current.index, previousMax: previous.max, currentMin: current.min,
        }))
      }
    }
  }
  return { pricing, error, structured }
}

export function parseGroupModelPricingValue(raw: string, t: Translate): Record<string, GroupModelPricing> {
  const result = inspectPricing(raw, t)
  if (result.error) throw new Error(result.error)
  return result.pricing as Record<string, GroupModelPricing>
}
</script>

<script setup lang="ts">
import { computed, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'

const props = defineProps<{ modelValue: string }>()
const emit = defineEmits<{ 'update:modelValue': [value: string] }>()
const { t } = useI18n()
const id = useId()
const gridClass = 'grid min-w-0 grid-cols-[repeat(auto-fit,minmax(min(100%,8rem),1fr))] gap-2'
const rawMode = ref(false)
const newModel = ref('')
const nameError = ref('')
const inspection = computed(() => inspectPricing(props.modelValue, t))
const showRaw = computed(() => rawMode.value || !inspection.value.structured)
const models = computed(() => inspection.value.structured ? Object.entries(inspection.value.pricing ?? {}) as [string, JsonRecord][] : [])

function textValue(event: Event): string {
  return (event.target as HTMLInputElement | HTMLTextAreaElement).value
}

function updateRaw(event: Event) {
  rawMode.value = true
  nameError.value = ''
  emit('update:modelValue', textValue(event))
}

function save(next: JsonRecord) {
  emit('update:modelValue', JSON.stringify(next, null, 2))
}

function modelIndex(name: string): number {
  return models.value.findIndex(([key]) => name === key)
}

function addModel() {
  const name = newModel.value.trim()
  if (!name) return
  if (modelIndex(name) !== -1) {
    nameError.value = t('admin.channels.duplicateModels', [name])
    return
  }
  nameError.value = ''
  newModel.value = ''
  save({ ...inspection.value.pricing, [name]: {} })
}

function renameModel(model: string, event: Event) {
  const input = event.target as HTMLInputElement
  if (input.value === model) return
  const name = input.value.trim()
  if (!name || (name !== model && modelIndex(name) !== -1)) {
    nameError.value = name ? t('admin.channels.duplicateModels', [name]) : t('admin.groups.form.reasoningEffortModel')
    input.value = model
    return
  }
  nameError.value = ''
  input.value = name
  if (name !== model) save(Object.fromEntries(models.value.map(([key, value]) => [key === model ? name : key, value])))
}

function deleteModel(model: string) {
  nameError.value = ''
  save(Object.fromEntries(models.value.filter(([key]) => model !== key)))
}

function withField(source: JsonRecord, key: string, value: unknown): JsonRecord {
  const result = { ...source }
  if (value === '') delete result[key]
  else result[key] = value
  return result
}

function updateModel(model: string, entry: JsonRecord) {
  save({ ...inspection.value.pricing, [model]: entry })
}

function updateEffort(model: string, entry: JsonRecord, key: string, value: string) {
  updateModel(model, {
    ...entry,
    reasoning_effort_multipliers: withField(record(entry.reasoning_effort_multipliers) ?? {}, key, value),
  })
}

function intervals(entry: JsonRecord): JsonRecord[] {
  return (entry.intervals ?? []) as JsonRecord[]
}

function intervalBound(text: string, key: 'min_tokens' | 'max_tokens'): number | string | null {
  if (!text) return key === 'max_tokens' ? null : ''
  const value = Number(text)
  // Retain malformed/inexact drafts verbatim so the user can correct them without rounding.
  return /^-?\d+$/.test(text) && goInt(value) && numberSignature(text) === numberSignature(String(value)) ? value : text
}

function patchInterval(model: string, entry: JsonRecord, index: number, key: string, value: unknown) {
  updateModel(model, {
    ...entry,
    intervals: intervals(entry).map((row, i) => {
      if (i !== index) return row
      return key === 'min_tokens' ? { ...row, [key]: value } : withField(row, key, value)
    }),
  })
}

function addInterval(model: string, entry: JsonRecord) {
  const rows = intervals(entry)
  const lastBound = rows.at(-1)?.max_tokens
  updateModel(model, { ...entry, intervals: [...rows, { min_tokens: goInt(lastBound) ? lastBound : 0 }] })
}

function deleteInterval(model: string, entry: JsonRecord, index: number) {
  updateModel(model, { ...entry, intervals: intervals(entry).filter((_, i) => i !== index) })
}
</script>
