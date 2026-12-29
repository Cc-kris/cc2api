<template>
  <fieldset class="space-y-3 rounded-lg bg-gray-50 p-4 dark:bg-dark-700/50" data-testid="protocol-rules-editor">
    <div class="flex flex-wrap items-start justify-between gap-2">
      <div>
        <legend class="input-label mb-0">{{ t('admin.accounts.protocolRules.title') }}</legend>
        <p class="input-hint mt-0.5">
          {{ hasCustom
            ? t('admin.accounts.protocolRules.customHint')
            : t('admin.accounts.protocolRules.defaultHint') }}
        </p>
      </div>
      <div class="flex flex-wrap items-center gap-2">
        <button
          v-if="!hasCustom"
          type="button"
          data-testid="protocol-rules-customize"
          class="btn btn-secondary btn-sm"
          @click="enableCustom"
        >
          {{ t('admin.accounts.protocolRules.customize') }}
        </button>
        <button
          v-if="!hasCustom && malformed"
          type="button"
          data-testid="protocol-rules-restore-defaults"
          class="btn btn-secondary btn-sm"
          @click="restoreDefaults"
        >
          {{ t('admin.accounts.protocolRules.restoreDefaults') }}
        </button>
        <template v-else-if="hasCustom">
          <button
            type="button"
            data-testid="protocol-rules-add"
            class="btn btn-secondary btn-sm"
            :disabled="modelValue.length >= MAX_PROTOCOL_RULES"
            @click="addRule"
          >
            {{ t('admin.accounts.protocolRules.add') }}
          </button>
          <button
            type="button"
            data-testid="protocol-rules-restore-defaults"
            class="btn btn-secondary btn-sm"
            @click="restoreDefaults"
          >
            {{ t('admin.accounts.protocolRules.restoreDefaults') }}
          </button>
        </template>
      </div>
    </div>

    <!-- Read-only default rules preview when using profile defaults -->
    <div v-if="!hasCustom" class="space-y-1.5" data-testid="protocol-rules-defaults-preview">
      <div
        v-for="(rule, idx) in defaultRules"
        :key="`default-${idx}-${rule.pattern}`"
        class="flex flex-wrap items-center justify-between gap-2 rounded border border-gray-200 bg-white px-2.5 py-1.5 text-xs dark:border-dark-600 dark:bg-dark-800"
      >
        <span class="font-mono text-gray-800 dark:text-gray-200">{{ rule.pattern }}</span>
        <span class="text-gray-500 dark:text-gray-400">
          {{ rule.protocols && rule.protocols.length > 1 ? rule.protocols.join(' / ') : rule.protocol }}
        </span>
      </div>
      <p v-if="!defaultRules.length" class="text-xs text-gray-400">
        {{ t('admin.accounts.protocolRules.noDefaultRules') }}
      </p>
    </div>

    <!-- Editable custom rules list -->
    <div v-else class="space-y-2" data-testid="protocol-rules-custom-list">
      <div
        v-if="!modelValue.length"
        class="rounded border border-dashed border-gray-300 px-3 py-2 text-xs text-gray-500 dark:border-dark-600 dark:text-gray-400"
      >
        {{ t('admin.accounts.protocolRules.emptyCustom') }}
      </div>
      <div
        v-for="(rule, idx) in modelValue"
        :key="`custom-${idx}`"
        :data-testid="`protocol-rule-row-${idx}`"
        class="space-y-2 rounded border border-gray-200 bg-white p-2.5 dark:border-dark-600 dark:bg-dark-800"
      >
        <div class="grid grid-cols-1 gap-2 sm:grid-cols-[1fr_11rem_auto] sm:items-center">
          <input
            :value="rule.pattern"
            type="text"
            class="input font-mono text-xs"
            :data-testid="`protocol-rule-pattern-${idx}`"
            :placeholder="t('admin.accounts.protocolRules.patternPlaceholder')"
            @input="updatePattern(idx, ($event.target as HTMLInputElement).value)"
          />
          <select
            :value="rule.protocol"
            class="input text-xs"
            :data-testid="`protocol-rule-protocol-${idx}`"
            @change="updateProtocol(idx, ($event.target as HTMLSelectElement).value as MultiProtocolKey)"
          >
            <option v-for="proto in NATIVE_UPSTREAM_PROTOCOLS" :key="proto" :value="proto">
              {{ proto }}
            </option>
          </select>
          <div class="flex items-center gap-1">
            <button
              type="button"
              class="btn btn-secondary btn-sm px-2"
              :data-testid="`protocol-rule-up-${idx}`"
              :disabled="idx === 0"
              :title="t('admin.accounts.protocolRules.moveUp')"
              :aria-label="t('admin.accounts.protocolRules.moveUp')"
              @click="moveRule(idx, -1)"
            >
              ↑
            </button>
            <button
              type="button"
              class="btn btn-secondary btn-sm px-2"
              :data-testid="`protocol-rule-down-${idx}`"
              :disabled="idx === modelValue.length - 1"
              :title="t('admin.accounts.protocolRules.moveDown')"
              :aria-label="t('admin.accounts.protocolRules.moveDown')"
              @click="moveRule(idx, 1)"
            >
              ↓
            </button>
            <button
              type="button"
              class="btn btn-secondary btn-sm px-2 text-red-600 dark:text-red-400"
              :data-testid="`protocol-rule-remove-${idx}`"
              :title="t('common.delete')"
              :aria-label="t('common.delete')"
              @click="removeRule(idx)"
            >
              ×
            </button>
          </div>
        </div>
        <div class="flex flex-wrap items-center gap-3 text-[11px] text-gray-500 dark:text-gray-400">
          <span>{{ t('admin.accounts.protocolRules.additionalProtocols') }}:</span>
          <label
            v-for="proto in NATIVE_UPSTREAM_PROTOCOLS.filter((p) => p !== rule.protocol)"
            :key="`${idx}-extra-${proto}`"
            class="inline-flex cursor-pointer items-center gap-1"
          >
            <input
              type="checkbox"
              :data-testid="`protocol-rule-extra-${idx}-${proto}`"
              :checked="rule.protocols.includes(proto)"
              @change="toggleExtraProtocol(idx, proto, ($event.target as HTMLInputElement).checked)"
            />
            <span>{{ proto }}</span>
          </label>
        </div>
      </div>
    </div>

    <p
      v-if="malformed && !hasCustom"
      role="alert"
      data-testid="protocol-rules-malformed-warning"
      class="rounded border border-amber-300 bg-amber-50 px-2.5 py-1.5 text-xs text-amber-800 dark:border-amber-700/60 dark:bg-amber-900/20 dark:text-amber-300"
    >
      {{ t('admin.accounts.protocolRules.malformedWarning') }}
    </p>

    <p v-if="errorMessage" role="alert" data-testid="protocol-rules-error" class="text-xs text-red-600 dark:text-red-400">
      {{ errorMessage }}
    </p>
  </fieldset>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { getPlatformModeSpec, type MultiProtocolKey } from '@/constants/platformCatalog'
import {
  MAX_PROTOCOL_RULES,
  NATIVE_UPSTREAM_PROTOCOLS,
  type ProtocolRuleFormEntry,
  validateProtocolRules,
} from '@/utils/protocolRules'

const props = withDefaults(defineProps<{
  platform: string
  mode?: string
  hasCustom: boolean
  malformed?: boolean
  modelValue: ProtocolRuleFormEntry[]
}>(), {
  malformed: false,
})

const emit = defineEmits<{
  'update:hasCustom': [value: boolean]
  'update:modelValue': [value: ProtocolRuleFormEntry[]]
  customize: []
  'restore-defaults': []
}>()

const { t } = useI18n()

const defaultRules = computed(() => getPlatformModeSpec(props.platform, props.mode)?.protocol_rules ?? [])

const errorMessage = computed(() => {
  if (!props.hasCustom) return ''
  const err = validateProtocolRules(props.modelValue)
  if (!err) return ''
  const key = `admin.accounts.protocolRules.errors.${err.code}`
  return err.index !== undefined ? `${t(key)} (#${err.index + 1})` : t(key)
})

const cloneRules = () => props.modelValue.map((r) => ({ ...r, protocols: [...r.protocols] }))

const enableCustom = () => {
  const seed: ProtocolRuleFormEntry[] = defaultRules.value.map((rule) => ({
    pattern: rule.pattern,
    protocol: rule.protocol,
    protocols: (rule.protocols ?? []).filter((p) => p !== rule.protocol),
  }))
  emit('customize')
  emit('update:hasCustom', true)
  emit('update:modelValue', seed)
}

const restoreDefaults = () => {
  emit('restore-defaults')
  emit('update:hasCustom', false)
  emit('update:modelValue', [])
}

const addRule = () => {
  if (props.modelValue.length >= MAX_PROTOCOL_RULES) return
  emit('update:modelValue', [...cloneRules(), { pattern: '', protocol: 'chat_completions', protocols: [] }])
}

const removeRule = (index: number) => {
  const next = cloneRules()
  next.splice(index, 1)
  emit('update:modelValue', next)
}

const moveRule = (index: number, delta: -1 | 1) => {
  const target = index + delta
  if (target < 0 || target >= props.modelValue.length) return
  const next = cloneRules()
  const [item] = next.splice(index, 1)
  next.splice(target, 0, item)
  emit('update:modelValue', next)
}

const updatePattern = (index: number, pattern: string) => {
  const next = cloneRules()
  next[index].pattern = pattern
  emit('update:modelValue', next)
}

const updateProtocol = (index: number, protocol: MultiProtocolKey) => {
  const next = cloneRules()
  next[index].protocol = protocol
  next[index].protocols = next[index].protocols.filter((p) => p !== protocol)
  emit('update:modelValue', next)
}

const toggleExtraProtocol = (index: number, proto: MultiProtocolKey, checked: boolean) => {
  const next = cloneRules()
  const extras = next[index].protocols.filter((p) => p !== proto && p !== next[index].protocol)
  if (checked) extras.push(proto)
  next[index].protocols = extras
  emit('update:modelValue', next)
}
</script>
