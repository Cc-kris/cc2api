const scopes = ['account', 'provider', 'request'] as const
const reasons = {
  grok_oauth_credential_revoked: 'revoked',
  grok_oauth_credentials_missing: 'missing',
  grok_oauth_entitlement_action_required: 'entitlement',
  grok_oauth_proxy_invalid: 'proxy',
  grok_oauth_refresh_transient: 'transient',
  grok_oauth_provider_config: 'configuration',
  grok_oauth_provider_unavailable: 'unavailable',
  grok_oauth_account_state_changed: 'changed',
  grok_oauth_account_state_update_failed: 'update',
  grok_oauth_failover_timeout: 'timeout',
} as const

type Scope = typeof scopes[number]
type Reason = typeof reasons[keyof typeof reasons]

export function getAccountAuthAttempts(payload?: string): Array<{ scope?: Scope; reason?: Reason }> {
  if (!payload) return []
  let attempts: unknown
  try {
    attempts = JSON.parse(payload)
  } catch {
    return []
  }
  if (!Array.isArray(attempts)) return []
  return attempts.flatMap((attempt) => {
    if (!attempt || typeof attempt !== 'object' || attempt.stage !== 'account_auth') return []
    const scope = scopes.find((value) => value === attempt.scope)
    const reason = typeof attempt.reason === 'string' && Object.prototype.hasOwnProperty.call(reasons, attempt.reason)
      ? reasons[attempt.reason as keyof typeof reasons]
      : undefined
    return [{ scope, reason }]
  })
}
