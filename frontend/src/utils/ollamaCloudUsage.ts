import type { Account, AccountPlatform, AccountType } from '@/types'

const officialPlatforms = new Set<AccountPlatform>(['ollama', 'openai', 'anthropic', 'kimi', 'zhipu', 'deepseek'])

export function canConfigureOllamaCloudSession(platform: AccountPlatform, type: AccountType, baseUrl: unknown): boolean {
  // Match isOllamaCloudBaseURL without letting URL parsing normalize ports or paths.
  if (type !== 'apikey' || !officialPlatforms.has(platform) || typeof baseUrl !== 'string') return false
  const match = /^https:\/\/(?:www\.)?ollama\.com(?::443)?(\/v1)?$/i.exec(baseUrl.trim())
  return match !== null && (match[1] === undefined || match[1] === '/v1')
}

export function isOfficialOllamaCloudAccount(account: Pick<Account, 'platform' | 'type' | 'credentials' | 'ollama_cloud_usage_eligible'>): boolean {
  if (account.credentials?.base_url !== undefined) {
    return canConfigureOllamaCloudSession(account.platform, account.type, account.credentials.base_url)
  }
  return account.type === 'apikey' && officialPlatforms.has(account.platform) && account.ollama_cloud_usage_eligible === true
}

export function setOllamaCloudSession(credentials: Record<string, unknown>, eligible: boolean, draft: string, remove = false): void {
  // Only send an explicit replacement or removal. Omission preserves a redacted value server-side.
  delete credentials.session_cookie
  if (!eligible) return
  const replacement = draft.trim()
  if (remove || replacement) credentials.session_cookie = remove ? '' : replacement
}
