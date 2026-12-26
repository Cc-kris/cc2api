import { describe, expect, it } from 'vitest'
import { canConfigureOllamaCloudSession, isOfficialOllamaCloudAccount, setOllamaCloudSession } from '../ollamaCloudUsage'
import { buildAccountUsageRefreshKey, canLoadAccountUsage, getAccountUsageCacheTTL } from '../accountUsageRefresh'
import type { Account } from '@/types'

const official = 'https://ollama.com'

describe('Ollama Cloud session credentials', () => {
  it.each(['ollama', 'openai', 'anthropic', 'kimi', 'zhipu', 'deepseek'] as const)('accepts official API-key accounts filed under %s', (platform) => {
    expect(canConfigureOllamaCloudSession(platform, 'apikey', official)).toBe(true)
  })

  it('accepts the official host aliases, port 443, and the exact optional /v1 path', () => {
    expect(canConfigureOllamaCloudSession('kimi', 'apikey', ' HTTPS://WWW.OLLAMA.COM:443/v1 ')).toBe(true)
    expect(canConfigureOllamaCloudSession('ollama', 'oauth', official)).toBe(false)
    expect(canConfigureOllamaCloudSession('gemini', 'apikey', official)).toBe(false)
  })

  it.each([
    '', 'http://ollama.com', 'https://ollama.com/', 'https://ollama.com/V1', 'https://ollama.com:0443',
    'https://ollama.com:1443', 'https://ollama.com/./v1', 'https://ollama.com/%761', 'https://ollama.com/v1/',
    'https://ollama.com?', 'https://ollama.com#', 'https://@ollama.com', 'https://ollama.com.example.test',
    'https://ollama.com.', 'https://ollama.com\\v1'
  ])('rejects an ineligible URL (%s)', (url) => {
    expect(canConfigureOllamaCloudSession('ollama', 'apikey', url)).toBe(false)
  })

  it('recognizes safe lite metadata and gives an explicit base URL precedence', () => {
    const lite = { id: 1, platform: 'kimi', type: 'apikey', ollama_cloud_usage_eligible: true, ollama_cloud_session_configured: true } as Account
    expect(isOfficialOllamaCloudAccount(lite)).toBe(true)
    expect(canLoadAccountUsage(lite)).toBe(true)
    expect(getAccountUsageCacheTTL(lite)).toBe(15 * 60_000)
    expect(isOfficialOllamaCloudAccount({ ...lite, credentials: { base_url: 'https://api.moonshot.cn' } })).toBe(false)
    expect(isOfficialOllamaCloudAccount({ ...lite, type: 'oauth' })).toBe(false)
    expect(isOfficialOllamaCloudAccount({ ...lite, platform: 'gemini' })).toBe(false)
    expect(isOfficialOllamaCloudAccount({ ...lite, ollama_cloud_usage_eligible: false })).toBe(false)
    expect(buildAccountUsageRefreshKey(lite)).toBe(buildAccountUsageRefreshKey({
      ...lite, credentials_status: { has_session_cookie: true }, updated_at: 'changed'
    }))
    expect(buildAccountUsageRefreshKey(lite)).not.toBe(buildAccountUsageRefreshKey({
      ...lite, ollama_cloud_session_configured: false
    }))
  })

  it('omits a blank or hidden draft and never echoes a returned session', () => {
    const credentials = { base_url: official, session_cookie: 'synthetic-old' }
    setOllamaCloudSession(credentials, true, '   ')
    expect(credentials).toEqual({ base_url: official })
    setOllamaCloudSession(credentials, false, 'session=synthetic-hidden', true)
    expect(credentials).toEqual({ base_url: official })
  })

  it('sends only an explicit replacement or removal', () => {
    const credentials = { base_url: official }
    setOllamaCloudSession(credentials, true, ' session=synthetic-new ')
    expect(credentials).toEqual({ base_url: official, session_cookie: 'session=synthetic-new' })
    setOllamaCloudSession(credentials, true, 'session=synthetic-unsaved', true)
    expect(credentials).toEqual({ base_url: official, session_cookie: '' })
  })
})
