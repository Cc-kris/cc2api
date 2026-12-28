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

/**
 * Strictly mirrors backend isOpenCodeGoBaseURL:
 * only https://opencode.ai(:443)?/zen/go(/v1)?/? with no query, hash, or userinfo.
 * Zen pay-as-you-go endpoints (/zen, /zen/v1) are rejected.
 */
export function isOpenCodeGoBaseURL(raw: unknown): boolean {
  if (typeof raw !== 'string') return false
  const trimmed = raw.trim()
  if (!trimmed || /[?#\\]/.test(trimmed)) return false
  try {
    const parsed = new URL(trimmed)
    if (parsed.protocol !== 'https:' || parsed.username || parsed.password) return false
    const host = parsed.hostname.toLowerCase()
    if (host !== 'opencode.ai') return false
    const authority = parsed.host.toLowerCase()
    if (authority !== 'opencode.ai' && authority !== 'opencode.ai:443') return false
    const path = parsed.pathname.replace(/\/$/, '').toLowerCase()
    return path === '/zen/go/v1' || path === '/zen/go'
  } catch {
    return false
  }
}

/**
 * Strictly mirrors backend IsOpenCodeGoUsageAccount:
 * - Only API key accounts qualify.
 * - platform === 'opencode_go': eligible iff account_mode !== 'zen' (default is 'go').
 * - Mount whitelist platforms (openai/anthropic/kimi/zhipu/deepseek/minimax):
 *   eligible iff credentials.base_url points to official /zen/go or /zen/go/v1.
 */
export function isOpenCodeGoUsageAccount(
  account: Pick<Account, 'platform' | 'type' | 'credentials' | 'opencode_go_usage'> | null | undefined,
): boolean {
  if (!account || account.type !== 'apikey') return false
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
