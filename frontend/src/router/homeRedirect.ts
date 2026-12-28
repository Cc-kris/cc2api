import type { LocationQuery, RouteLocationNormalized } from 'vue-router'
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

/**
 * Builds a redirect location for `/` and `/home` while preserving query and hash.
 */
export function buildHomeRedirectLocation(
  to: Pick<RouteLocationNormalized, 'query' | 'hash'>,
  isAuthenticated: boolean,
  isAdmin: boolean,
  backendModeEnabled: boolean,
  role?: unknown
): { path: string; query: LocationQuery; hash: string } {
  return {
    path: resolveHomeRedirectPath(isAuthenticated, isAdmin, backendModeEnabled, role),
    query: to.query,
    hash: to.hash
  }
}
