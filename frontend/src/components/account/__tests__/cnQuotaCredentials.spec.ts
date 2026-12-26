import { describe, expect, it } from 'vitest'
import { applyCNQuotaForm, readCNQuotaForm } from '../cnQuotaCredentials'

describe('CN quota credentials', () => {
  it('reads and writes optional coding-plan values without losing credentials', () => {
    const credentials: Record<string, unknown> = { api_key: 'synthetic', account_mode: 'coding', quota_url: ' https://custom.test/quota ' }
    const form = readCNQuotaForm(credentials)
    expect(form.accountMode).toBe('coding')
    expect(form.quotaUrl).toBe(' https://custom.test/quota ')
    applyCNQuotaForm(credentials, 'zhipu', { ...form, organization: ' org-demo ', project: ' proj-demo ' })
    expect(credentials).toMatchObject({ api_key: 'synthetic', account_mode: 'coding', quota_url: 'https://custom.test/quota', zhipu_organization: 'org-demo', zhipu_project: 'proj-demo' })
  })

  it('removes cleared optional values and ignores team IDs on other platforms', () => {
    const credentials: Record<string, unknown> = { account_mode: 'coding', quota_url: 'https://old.test', balance_url: 'https://balance.test', zhipu_organization: 'org', zhipu_project: 'project' }
    applyCNQuotaForm(credentials, 'kimi', { accountMode: 'coding', quotaUrl: '', balanceUrl: '', organization: '', project: '' })
    expect(credentials).toEqual({ account_mode: 'coding' })
  })
})
