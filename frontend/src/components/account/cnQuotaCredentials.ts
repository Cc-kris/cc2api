export interface CNQuotaForm {
  accountMode: 'payg' | 'coding'
  quotaUrl: string
  balanceUrl: string
  organization: string
  project: string
}

export function readCNQuotaForm(credentials: Record<string, unknown> = {}): CNQuotaForm {
  const text = (key: string) => typeof credentials[key] === 'string' ? credentials[key] as string : ''
  return {
    accountMode: credentials.account_mode === 'coding' ? 'coding' : 'payg',
    quotaUrl: text('quota_url'),
    balanceUrl: text('balance_url'),
    organization: text('zhipu_organization'),
    project: text('zhipu_project')
  }
}

// Mutate the complete credential object so editing can remove old optional
// values while preserving unrelated credentials and an existing API key.
export function applyCNQuotaForm(credentials: Record<string, unknown>, platform: string, form: CNQuotaForm): void {
  credentials.account_mode = platform !== 'deepseek' ? form.accountMode : 'payg'
  for (const [key, value] of [
    ['quota_url', form.quotaUrl],
    ['balance_url', form.balanceUrl],
    ['zhipu_organization', platform === 'zhipu' && form.accountMode === 'coding' ? form.organization : ''],
    ['zhipu_project', platform === 'zhipu' && form.accountMode === 'coding' && form.organization.trim() ? form.project : '']
  ]) {
    if (value?.trim()) credentials[key as string] = value.trim()
    else delete credentials[key as string]
  }
}
