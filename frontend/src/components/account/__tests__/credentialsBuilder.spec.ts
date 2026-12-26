import { describe, it, expect } from 'vitest'
import {
  ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY,
  applyAntigravityProjectID,
  applyInterceptWarmup,
  getHeaderOverrideTemplate,
  isHeaderOverrideCapable,
  isValidGrokUpstreamBaseUrl,
  validateHeaderOverrideRows
} from '../credentialsBuilder'

describe('getHeaderOverrideTemplate', () => {
  const anthropic = [
    'user-agent', 'x-app', 'anthropic-beta', 'anthropic-version',
    'anthropic-dangerous-direct-browser-access', 'x-stainless-lang', 'x-stainless-package-version',
    'x-stainless-os', 'x-stainless-arch', 'x-stainless-runtime', 'x-stainless-runtime-version',
    'x-stainless-retry-count', 'x-stainless-timeout'
  ]
  const openai = ['user-agent', 'originator', 'openai-beta', 'version', 'accept', 'accept-language']

  it.each([
    { platform: 'openai', names: openai },
    { platform: 'anthropic', names: anthropic },
    { platform: 'kimi', names: anthropic },
    { platform: 'zhipu', names: anthropic },
    { platform: 'deepseek', names: anthropic },
    { platform: 'grok', names: [] },
    { platform: 'unknown', names: [] }
  ])('returns valid empty placeholders for $platform', ({ platform, names }) => {
    const rows = getHeaderOverrideTemplate(platform)
    expect(rows).toEqual(names.map(name => ({ name, value: '' })))
    expect(validateHeaderOverrideRows(rows)).toBeNull()
  })

  it.each(['openai', 'anthropic', 'kimi'])('isolates edits across %s templates', platform => {
    const first = getHeaderOverrideTemplate(platform)
    first[0].value = 'edited'
    const next = getHeaderOverrideTemplate(platform)
    expect(next).not.toBe(first)
    expect(next[0]).not.toBe(first[0])
    expect(next[0].value).toBe('')
  })

  it('returns independent empty arrays for unsupported platforms', () => {
    const first = getHeaderOverrideTemplate('grok')
    const next = getHeaderOverrideTemplate('unknown')
    expect(first).toEqual([])
    expect(next).toEqual([])
    expect(next).not.toBe(first)
  })
})

describe('isHeaderOverrideCapable (T25)', () => {
  it.each(['anthropic', 'openai', 'kimi', 'zhipu', 'deepseek'])(
    '%s apikey is eligible',
    (platform) => {
      expect(isHeaderOverrideCapable(platform, 'apikey')).toBe(true)
    }
  )

  it.each(['kimi', 'zhipu', 'deepseek', 'anthropic', 'openai'])(
    '%s oauth is not eligible',
    (platform) => {
      expect(isHeaderOverrideCapable(platform, 'oauth')).toBe(false)
    }
  )

  it('keeps grok apikey and oauth eligible', () => {
    expect(isHeaderOverrideCapable('grok', 'apikey')).toBe(true)
    expect(isHeaderOverrideCapable('grok', 'oauth')).toBe(true)
  })

  it('keeps gemini ineligible', () => {
    expect(isHeaderOverrideCapable('gemini', 'apikey')).toBe(false)
  })
})

describe('isValidGrokUpstreamBaseUrl', () => {
  it.each(['https://api.x.ai', 'https://api.x.ai/v1/', 'https://relay.example.com/team/v1'])('allows %s', (url) => {
    expect(isValidGrokUpstreamBaseUrl(url)).toBe(true)
  })

  it.each(['https://api.x.ai/v1?', 'https://api.x.ai/v1?key=value', 'https://api.x.ai/v1#', 'https://api.x.ai/v2', 'http://api.x.ai/v1'])('rejects %s', (url) => {
    expect(isValidGrokUpstreamBaseUrl(url)).toBe(false)
  })
})

describe('applyInterceptWarmup', () => {
  it('create + enabled=true: should set intercept_warmup_requests to true', () => {
    const creds: Record<string, unknown> = { access_token: 'tok' }
    applyInterceptWarmup(creds, true, 'create')
    expect(creds.intercept_warmup_requests).toBe(true)
  })

  it('create + enabled=false: should not add the field', () => {
    const creds: Record<string, unknown> = { access_token: 'tok' }
    applyInterceptWarmup(creds, false, 'create')
    expect('intercept_warmup_requests' in creds).toBe(false)
  })

  it('edit + enabled=true: should set intercept_warmup_requests to true', () => {
    const creds: Record<string, unknown> = { api_key: 'sk' }
    applyInterceptWarmup(creds, true, 'edit')
    expect(creds.intercept_warmup_requests).toBe(true)
  })

  it('edit + enabled=false + field exists: should delete the field', () => {
    const creds: Record<string, unknown> = { api_key: 'sk', intercept_warmup_requests: true }
    applyInterceptWarmup(creds, false, 'edit')
    expect('intercept_warmup_requests' in creds).toBe(false)
  })

  it('edit + enabled=false + field absent: should not throw', () => {
    const creds: Record<string, unknown> = { api_key: 'sk' }
    applyInterceptWarmup(creds, false, 'edit')
    expect('intercept_warmup_requests' in creds).toBe(false)
  })

  it('should not affect other fields', () => {
    const creds: Record<string, unknown> = {
      api_key: 'sk',
      base_url: 'url',
      intercept_warmup_requests: true
    }
    applyInterceptWarmup(creds, false, 'edit')
    expect(creds.api_key).toBe('sk')
    expect(creds.base_url).toBe('url')
    expect('intercept_warmup_requests' in creds).toBe(false)
  })
})

describe('applyAntigravityProjectID', () => {
  it('create + project id: trims and stores configured project fallback', () => {
    const creds: Record<string, unknown> = { access_token: 'tok' }
    applyAntigravityProjectID(creds, '  configured-project  ', 'create')
    expect(creds[ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY]).toBe('configured-project')
  })

  it('create + empty project id: should not add the field', () => {
    const creds: Record<string, unknown> = { access_token: 'tok' }
    applyAntigravityProjectID(creds, '   ', 'create')
    expect(ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY in creds).toBe(false)
  })

  it.each(['', '   '])('edit + blank project id clears only the configured fallback (%j)', (value) => {
    const otherCredentials = {
      project_id: 'synthetic-onboard-project',
      refresh_token: 'synthetic-existing-refresh',
      plan_type: 'pro',
      model_mapping: { 'gemini-*': 'gemini-2.5-flash' }
    }
    const creds = { ...otherCredentials, [ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY]: 'old-project' }
    applyAntigravityProjectID(creds, value, 'edit')
    expect(creds).toEqual(otherCredentials)
  })

  it('does not affect onboard project_id or other credentials', () => {
    const creds: Record<string, unknown> = {
      project_id: 'onboard-project',
      model_mapping: { 'gemini-*': 'gemini-2.5-flash' }
    }
    applyAntigravityProjectID(creds, 'configured-project', 'edit')
    expect(creds.project_id).toBe('onboard-project')
    expect(creds.model_mapping).toEqual({ 'gemini-*': 'gemini-2.5-flash' })
    expect(creds[ANTIGRAVITY_PROJECT_ID_CREDENTIAL_KEY]).toBe('configured-project')
  })
})
