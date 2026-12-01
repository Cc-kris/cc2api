import { reactive, watchSyncEffect } from 'vue'
import type { AccountPlatform, GroupPlatform } from '@/types'
import { listGroupPlatforms, listPlatforms, platformLabel } from './platformCatalog'

// Type aliases keep the options assignable to Select's Record<string, unknown>[].
export type PlatformOption<T extends string = string> = {
  value: T
  label: string
}

/** Every registered concrete platform, including account-only platforms. */
export const CONCRETE_PLATFORM_OPTIONS: PlatformOption<AccountPlatform>[] = reactive([])

/** Only platforms on which a group can be created. Composite is not a backend platform. */
export const GROUP_PLATFORM_OPTIONS: PlatformOption<GroupPlatform>[] = reactive([])

watchSyncEffect(() => {
  CONCRETE_PLATFORM_OPTIONS.splice(
    0,
    CONCRETE_PLATFORM_OPTIONS.length,
    ...listPlatforms().map(spec => ({ value: spec.id, label: platformLabel(spec.id) }))
  )
  GROUP_PLATFORM_OPTIONS.splice(
    0,
    GROUP_PLATFORM_OPTIONS.length,
    ...listGroupPlatforms().map(spec => ({ value: spec.id, label: platformLabel(spec.id) }))
  )
})
