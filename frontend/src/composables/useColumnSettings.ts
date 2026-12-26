import { reactive } from 'vue'

export interface UseColumnSettingsOptions {
  storageKey: string
  versionKey?: string
  version?: number
  validColumnKeys: () => Iterable<string>
  alwaysVisibleColumns?: Iterable<string>
  defaultHiddenColumns?: Iterable<string>
  versionNewHiddenColumns?: Record<number, string[]>
}

export function useColumnSettings(options: UseColumnSettingsOptions) {
  const versionKey = options.versionKey ?? `${options.storageKey}.version`
  const targetVersion = options.version ?? 1
  const alwaysVisible = new Set(options.alwaysVisibleColumns ?? [])
  const defaultHidden = [...(options.defaultHiddenColumns ?? [])]
  const hiddenColumns = reactive<Set<string>>(new Set())

  const saveColumnsToStorage = () => {
    try {
      localStorage.setItem(options.storageKey, JSON.stringify([...hiddenColumns]))
      localStorage.setItem(versionKey, String(targetVersion))
    } catch (error) {
      console.error(`Failed to save column settings (${options.storageKey}):`, error)
    }
  }

  const loadSavedColumns = () => {
    hiddenColumns.clear()
    const validKeys = new Set(options.validColumnKeys())
    try {
      const saved = localStorage.getItem(options.storageKey)
      const savedVersionRaw = localStorage.getItem(versionKey)
      const savedVersion = savedVersionRaw ? Number(savedVersionRaw) : 1

      if (saved) {
        const parsed = JSON.parse(saved)
        if (Array.isArray(parsed)) {
          parsed
            .filter(
              (key): key is string =>
                typeof key === 'string' && validKeys.has(key) && !alwaysVisible.has(key)
            )
            .forEach((key) => hiddenColumns.add(key))
        }

        if (options.versionNewHiddenColumns && Number.isFinite(savedVersion)) {
          for (const [verStr, cols] of Object.entries(options.versionNewHiddenColumns)) {
            const ver = Number(verStr)
            if (ver > savedVersion && ver <= targetVersion) {
              for (const key of cols) {
                if (validKeys.has(key) && !alwaysVisible.has(key)) {
                  hiddenColumns.add(key)
                }
              }
            }
          }
        }
      } else {
        defaultHidden.forEach((key) => {
          if (validKeys.has(key) && !alwaysVisible.has(key)) {
            hiddenColumns.add(key)
          }
        })
      }

      localStorage.setItem(versionKey, String(targetVersion))
    } catch (error) {
      console.error(`Failed to load column settings (${options.storageKey}):`, error)
      hiddenColumns.clear()
      defaultHidden.forEach((key) => {
        if (validKeys.has(key) && !alwaysVisible.has(key)) {
          hiddenColumns.add(key)
        }
      })
    }
  }

  const toggleColumn = (key: string) => {
    if (alwaysVisible.has(key)) return
    if (hiddenColumns.has(key)) {
      hiddenColumns.delete(key)
    } else {
      hiddenColumns.add(key)
    }
    saveColumnsToStorage()
  }

  const isColumnVisible = (key: string) => alwaysVisible.has(key) || !hiddenColumns.has(key)

  return {
    hiddenColumns,
    loadSavedColumns,
    saveColumnsToStorage,
    toggleColumn,
    isColumnVisible
  }
}
