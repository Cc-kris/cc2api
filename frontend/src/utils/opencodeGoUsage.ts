import type { Account, OpenCodeGoUsageSettings, OpenCodeGoUsageSnapshot } from '@/types'

export const OPENCODE_GO_USAGE_MOUNT_PLATFORMS = new Set<string>([
  'openai',
  'anthropic',
  'kimi',
  'zhipu',
  'deepseek',
  'minimax',
])

export const OPENCODE_GO_USAGE_DEFAULTS: OpenCodeGoUsageSettings = {
  enabled: false,
  interval_minutes: 15,
  debounce_minutes: 1,
}

export const OPENCODE_GO_USAGE_INTERVAL_MIN = 5
export const OPENCODE_GO_USAGE_INTERVAL_MAX = 1440
export const OPENCODE_GO_USAGE_DEBOUNCE_MIN = 1
export const OPENCODE_GO_USAGE_DEBOUNCE_MAX = 60

const OPENCODE_GO_BASE_URL_RE = /^https:\/\/opencode\.ai(?::443)?\/zen\/go(?:\/v1)?\/?$/i

/**
 * Strictly mirrors backend isOpenCodeGoBaseURL without relying on URL normalization:
 * rejects path traversal (/a/../zen/go), percent-encoding (/%2e/zen/go),
 * userinfo (https://@opencode.ai/...), leading-zero or empty ports (:0443, :),
 * missing slashes (https:opencode.ai/...), non-https, query strings, and fragments.
 */
export function isOpenCodeGoBaseURL(raw: unknown): boolean {
  if (typeof raw !== 'string') return false
  return OPENCODE_GO_BASE_URL_RE.test(raw.trim())
}

/**
 * Strictly mirrors backend IsOpenCodeGoUsageAccount across both full and lite DTOs:
 * - Only API key accounts qualify.
 * - Lite DTO (credentials omitted / not an object): strictly trust server-emitted
 *   account.opencode_go_usage?.eligible === true so Zen accounts are never misclassified as Go.
 * - Full DTO (credentials object present):
 *   - platform === 'opencode_go': eligible iff account_mode !== 'zen' (default is 'go').
 *   - Mount whitelist platforms (openai/anthropic/kimi/zhipu/deepseek/minimax):
 *     eligible iff credentials.base_url strictly matches official /zen/go or /zen/go/v1.
 */
export function isOpenCodeGoUsageAccount(
  account: Pick<Account, 'platform' | 'type' | 'credentials' | 'opencode_go_usage'> | null | undefined,
): boolean {
  if (!account || account.type !== 'apikey') return false
  const hasCredentials = account.credentials != null && typeof account.credentials === 'object'
  if (!hasCredentials) {
    return account.opencode_go_usage?.eligible === true
  }
  if (account.platform === 'opencode_go') {
    const mode = typeof account.credentials?.account_mode === 'string'
      ? account.credentials.account_mode.trim()
      : ''
    return mode !== 'zen'
  }
  if (!OPENCODE_GO_USAGE_MOUNT_PLATFORMS.has(account.platform)) return false
  if (account.credentials?.base_url !== undefined) {
    return isOpenCodeGoBaseURL(account.credentials.base_url)
  }
  return account.opencode_go_usage?.eligible === true
}

export function isForbiddenOpenCodeGoSnapshot(snapshot: OpenCodeGoUsageSnapshot | null | undefined): boolean {
  if (!snapshot) return false
  return snapshot.http_status === 403 || snapshot.last_error === 'forbidden'
}

export function hasOpenCodeGoWindowData(snapshot: OpenCodeGoUsageSnapshot | null | undefined): boolean {
  const data = snapshot?.data
  if (!data) return false
  return Boolean(data.rolling || data.weekly || data.monthly)
}

export type OpenCodeGoSettingsValidationError =
  | 'intervalInvalid'
  | 'debounceInvalid'
  | 'debounceMustBeLess'

export function validateOpenCodeGoUsageSettings(
  settings: Pick<OpenCodeGoUsageSettings, 'interval_minutes' | 'debounce_minutes'>,
): OpenCodeGoSettingsValidationError | null {
  const { interval_minutes: interval, debounce_minutes: debounce } = settings
  if (
    !Number.isInteger(interval) ||
    interval < OPENCODE_GO_USAGE_INTERVAL_MIN ||
    interval > OPENCODE_GO_USAGE_INTERVAL_MAX
  ) {
    return 'intervalInvalid'
  }
  if (
    !Number.isInteger(debounce) ||
    debounce < OPENCODE_GO_USAGE_DEBOUNCE_MIN ||
    debounce > OPENCODE_GO_USAGE_DEBOUNCE_MAX
  ) {
    return 'debounceInvalid'
  }
  if (debounce >= interval) {
    return 'debounceMustBeLess'
  }
  return null
}
