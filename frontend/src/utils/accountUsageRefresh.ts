import type { Account } from '@/types'
import { isOfficialOllamaCloudAccount } from '@/utils/ollamaCloudUsage'
import { isOpenCodeGoUsageAccount } from '@/utils/opencodeGoUsage'

export const ACCOUNT_USAGE_DESKTOP_QUERY = '(min-width: 768px)'
export const ACCOUNT_USAGE_CACHE_TTL = 5 * 60 * 1000

export function getAccountUsageCacheTTL(account: Pick<Account, 'platform' | 'type' | 'credentials' | 'ollama_cloud_usage_eligible'>): number {
  return isOfficialOllamaCloudAccount(account) ? 15 * 60 * 1000 : ACCOUNT_USAGE_CACHE_TTL
}

export function canLoadAccountUsage(account: Pick<Account, 'platform' | 'type' | 'credentials' | 'ollama_cloud_usage_eligible' | 'opencode_go_usage'>): boolean {
  if (isOpenCodeGoUsageAccount(account)) return false
  if (isOfficialOllamaCloudAccount(account)) return true
  const { platform, type } = account
  switch (platform) {
    case 'anthropic': return type === 'oauth' || type === 'setup-token'
    case 'gemini':
    case 'ollama': return true
    case 'antigravity':
    case 'grok':
    case 'openai': return type === 'oauth'
    default: return false
  }
}

const normalizeUsageRefreshValue = (value: unknown): string => {
  if (value == null) return ''
  return String(value)
}

export const buildOpenAIUsageRefreshKey = (account: Pick<Account, 'id' | 'platform' | 'type' | 'updated_at' | 'last_used_at' | 'rate_limit_reset_at' | 'extra'>): string => {
  if (account.platform !== 'openai' || account.type !== 'oauth') {
    return ''
  }

  const extra = account.extra ?? {}
  return [
    account.id,
    account.updated_at,
    account.last_used_at,
    account.rate_limit_reset_at,
    extra.codex_usage_updated_at,
    extra.codex_5h_used_percent,
    extra.codex_5h_reset_at,
    extra.codex_5h_reset_after_seconds,
    extra.codex_5h_window_minutes,
    extra.codex_7d_used_percent,
    extra.codex_7d_reset_at,
    extra.codex_7d_reset_after_seconds,
    extra.codex_7d_window_minutes
  ].map(normalizeUsageRefreshValue).join('|')
}

function sortedSnapshot(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sortedSnapshot)
  if (value && typeof value === 'object') {
    const record = value as Record<string, unknown>
    return Object.fromEntries(Object.keys(record).sort().map(key => [key, sortedSnapshot(record[key])]))
  }
  return value
}

function nonblankString(value: unknown): string | undefined {
  return typeof value === 'string' ? value.trim() || undefined : undefined
}

function snapshot(value: unknown): Record<string, unknown> | undefined {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Record<string, unknown> : undefined
}

const grokPlanKey = (plan: unknown) => nonblankString(plan)?.toLowerCase().replace(/[\s_-]+/g, '')

function isFreshQuotaSignal(value: unknown, now: number): boolean {
  const age = now - Date.parse(nonblankString(value) ?? '')
  return age >= -5 * 60_000 && age <= 24 * 60 * 60_000
}

type GrokPlanEvidence = Pick<Account, 'credentials' | 'extra'> & { parent_plan_type?: string | null }

export function getGrokAccountPlan(account: GrokPlanEvidence, now = Date.now()): string | undefined {
  const extra = account.extra
  const canonical = snapshot(extra?.grok_usage_snapshot)
  const legacy = snapshot(extra?.grok_quota_snapshot)
  const quota = canonical ?? legacy
  const billingPlan = nonblankString(snapshot(extra?.grok_billing_snapshot)?.plan)
  const credential = nonblankString(account.credentials?.subscription_tier)
  const credentialKey = grokPlanKey(credential)
  // The JWT plan wins unless it is the ambiguous SuperGrokPro alias.
  if (credentialKey && credentialKey !== 'supergrokpro') return credential
  if (quota && (credentialKey === 'supergrokpro' || ['supergrok', 'supergrokpro'].includes(grokPlanKey(billingPlan) ?? ''))) {
    const model = nonblankString(quota.model)?.toLowerCase().replace(/^(x-ai|xai)\//, '') ?? ''
    const fromResponses = (model === 'grok-4.5' || model.startsWith('grok-4.5-')) &&
      isFreshQuotaSignal(nonblankString(quota.last_headers_seen_at) ?? quota.updated_at, now) &&
      (Number(snapshot(quota.requests)?.limit) >= 8300 || Number(snapshot(quota.tokens)?.limit) >= 53_000_000)
    const carriedHint = grokPlanKey(quota.plan_from_45_responses) === 'supergrokheavy' &&
      isFreshQuotaSignal(quota.plan_from_45_responses_at, now)
    if (fromResponses || carriedHint) return 'SuperGrok Heavy'
  }
  if (credentialKey === 'supergrokpro') return billingPlan ?? 'SuperGrok'
  return billingPlan ?? nonblankString(canonical?.subscription_tier) ?? nonblankString(legacy?.subscription_tier) ??
    nonblankString(extra?.subscription_tier) ?? nonblankString(account.credentials?.plan_type) ?? nonblankString(account.parent_plan_type)
}

export function buildGrokUsageRefreshKey(account: Pick<Account, 'platform'> & GrokPlanEvidence): string {
  if (account.platform !== 'grok') return ''
  const extra = account.extra
  const canonical = extra?.grok_usage_snapshot as Record<string, unknown> | undefined
  return JSON.stringify([
    sortedSnapshot(extra?.grok_billing_snapshot),
    sortedSnapshot(canonical),
    nonblankString(canonical?.subscription_tier) ? null : sortedSnapshot(extra?.grok_quota_snapshot),
    nonblankString(account.credentials?.subscription_tier),
    nonblankString(extra?.subscription_tier),
    nonblankString(account.credentials?.plan_type),
    nonblankString(account.parent_plan_type)
  ])
}

export function accountUsageIdentity(account: Account): string {
  const accountType = isOfficialOllamaCloudAccount(account) ? `${account.type}/ollama-cloud` : account.type
  return `${account.id}/${account.platform}/${accountType}`
}

export function buildAccountUsageRefreshKey(account: Account): string {
  const identity = accountUsageIdentity(account)
  if (isOfficialOllamaCloudAccount(account)) {
    const configured = account.credentials_status?.has_session_cookie ?? account.ollama_cloud_session_configured ?? false
    return JSON.stringify([identity, configured])
  }
  return JSON.stringify([identity, buildOpenAIUsageRefreshKey(account), buildGrokUsageRefreshKey(account)])
}
