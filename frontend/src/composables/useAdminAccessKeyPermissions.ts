import { useI18n } from 'vue-i18n'
import type { AdminAccessPermission } from '@/api/admin/settings'
import { hasI18nKey } from '@/utils/apiError'

/**
 * Encode a backend permission ID into an i18n lookup key using ES2020-compatible
 * global regex replacements.
 */
export function encodeAdminAccessPermissionKey(id: string): string {
  return id.replace(/_/g, '_u').replace(/\./g, '_d')
}

// 权限 ID 是稳定协议；后端标签和分类可能始终是中文，不作为本地化回退值。
export function useAdminAccessKeyPermissions() {
  const { t, te } = useI18n()

  function hasKey(key: string): boolean {
    return hasI18nKey(te, key)
  }

  function permissionLabel(permission: AdminAccessPermission): string {
    const key = `adminAccessKeys.permissions.${encodeAdminAccessPermissionKey(permission.id)}.label`
    return hasKey(key) ? t(key) : t('adminAccessKeys.unknownPermission', { id: permission.id })
  }

  function permissionCategory(permission: AdminAccessPermission): string {
    const key = `adminAccessKeys.permissions.${encodeAdminAccessPermissionKey(permission.id)}.category`
    return hasKey(key) ? t(key) : t('adminAccessKeys.other')
  }

  return { permissionLabel, permissionCategory }
}
