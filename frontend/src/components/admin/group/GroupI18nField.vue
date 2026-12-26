<template>
  <div class="border-t pt-4">
    <p class="input-label">{{ t('admin.groups.i18n.title') }}</p>
    <p class="mb-3 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.groups.i18n.hint') }}</p>
    <div v-for="locale in GROUP_I18N_LOCALES" :key="locale" class="mb-3 grid gap-2 sm:grid-cols-2">
      <div class="text-sm font-medium text-gray-700 dark:text-gray-300 sm:col-span-2">
        {{ t(`admin.groups.i18n.languages.${locale}`) }}
        <span class="text-xs text-gray-400">({{ locale }})</span>
      </div>
      <input
        :id="`${id}-${locale}-name`"
        :name="`i18n_${locale}_name`"
        :value="value[locale]?.name ?? ''"
        type="text"
        autocomplete="off"
        class="input"
        :placeholder="t('admin.groups.i18n.namePlaceholder')"
        :aria-label="`${t(`admin.groups.i18n.languages.${locale}`)} ${t('admin.groups.i18n.nameLabel')}`"
        @input="update(locale, 'name', $event)"
      />
      <input
        :id="`${id}-${locale}-description`"
        :name="`i18n_${locale}_description`"
        :value="value[locale]?.description ?? ''"
        type="text"
        autocomplete="off"
        class="input"
        :placeholder="t('admin.groups.i18n.descriptionPlaceholder')"
        :aria-label="`${t(`admin.groups.i18n.languages.${locale}`)} ${t('admin.groups.i18n.descriptionLabel')}`"
        @input="update(locale, 'description', $event)"
      />
    </div>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import {
  GROUP_I18N_LOCALES,
  type GroupI18nField,
  type GroupI18nLocale,
  type GroupI18nMap,
} from './groupI18n'

defineProps<{ id: string }>()
const value = defineModel<GroupI18nMap>({ required: true })
const { t } = useI18n()

function update(locale: GroupI18nLocale, field: GroupI18nField, event: Event) {
  const next: GroupI18nMap = { ...value.value }
  next[locale] = { ...(next[locale] ?? {}), [field]: (event.target as HTMLInputElement).value }
  // Blank fields stay in the model until submit. Pruning on every keystroke would clear a
  // space typed into an empty input. The save path calls pruneGroupI18n.
  value.value = next
}
</script>
