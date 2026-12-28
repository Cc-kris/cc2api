import { resolveAdminHomePath } from '@/utils/adminAccess'

/**
 * Resolves the redirect target for hidden home routes (`/` and `/home`)
 * so the SPA stays aligned with backend embed redirects and never renders HomeView.
 */
export function resolveHomeRedirectPath(
  isAuthenticated: boolean,
  isAdmin: boolean,
  backendModeEnabled: boolean,
  role?: unknown
): string {
  if (!isAuthenticated) {
    return '/login'
  }
  if (backendModeEnabled && !isAdmin) {
    return '/login'
  }
  return isAdmin ? '/admin/dashboard' : resolveAdminHomePath(role)
}
