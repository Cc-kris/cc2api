// Locales that group translations can use. These match the local UI languages.
export const GROUP_I18N_LOCALES = ['zh', 'en', 'de', 'fr', 'ru'] as const

export type GroupI18nLocale = (typeof GROUP_I18N_LOCALES)[number]
export type GroupI18nField = 'name' | 'description'
export type GroupI18nMap = Record<string, Partial<Record<GroupI18nField, string>>>

// Copies the stored translations so the form never mutates the loaded group.
export function cloneGroupI18n(raw: GroupI18nMap | null | undefined): GroupI18nMap {
  const out: GroupI18nMap = {}
  if (!raw) return out
  for (const [locale, fields] of Object.entries(raw)) {
    out[locale] = { ...fields }
  }
  return out
}

// Drops fields that are blank after trimming and locales left with no fields.
// Text that is kept is not trimmed, so the saved value matches what the admin typed.
export function pruneGroupI18n(raw: GroupI18nMap): GroupI18nMap {
  const out: GroupI18nMap = {}
  for (const [locale, fields] of Object.entries(raw)) {
    const kept: Partial<Record<GroupI18nField, string>> = {}
    for (const field of ['name', 'description'] as const) {
      const value = fields[field]
      if (value !== undefined && value.trim() !== '') kept[field] = value
    }
    if (Object.keys(kept).length > 0) out[locale] = kept
  }
  return out
}
