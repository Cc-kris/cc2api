import { describe, expect, it } from 'vitest'
import { buildGrokUsageRefreshKey, buildOpenAIUsageRefreshKey, getGrokAccountPlan } from '../accountUsageRefresh'

const now = Date.parse('2026-11-19T10:00:00Z')
const grok = { platform: 'grok' as const, credentials: {} }

describe('Grok refresh evidence', () => {
  it('ignores nested key order and irrelevant legacy quota when a canonical tier exists', () => {
    const first = { ...grok, extra: { grok_usage_snapshot: { requests: { limit: 5, remaining: 2 }, subscription_tier: 'SuperGrok' }, grok_quota_snapshot: { subscription_tier: 'Free' } } }
    const reordered = { ...grok, extra: { grok_quota_snapshot: { subscription_tier: 'Premium' }, grok_usage_snapshot: { subscription_tier: 'SuperGrok', requests: { remaining: 2, limit: 5 } } } }
    expect(buildGrokUsageRefreshKey(first)).toBe(buildGrokUsageRefreshKey(reordered))
    expect(buildGrokUsageRefreshKey(first)).not.toBe(buildGrokUsageRefreshKey({ ...first, extra: { ...first.extra, grok_billing_snapshot: { plan: 'Premium' } } }))
    expect(buildGrokUsageRefreshKey(first)).not.toBe(buildGrokUsageRefreshKey({ ...first, credentials: { subscription_tier: 'Premium' } }))
  })

  it('uses a nonblank canonical tier before legacy and explicit JWT evidence before both', () => {
    const extra = { grok_billing_snapshot: { plan: ' ' }, grok_usage_snapshot: { subscription_tier: ' SuperGrok ' }, grok_quota_snapshot: { subscription_tier: 'Free' } }
    expect(getGrokAccountPlan({ ...grok, extra }, now)).toBe('SuperGrok')
    expect(getGrokAccountPlan({ ...grok, extra: { ...extra, grok_usage_snapshot: { subscription_tier: ' ' } } }, now)).toBe('Free')
    expect(getGrokAccountPlan({ extra, credentials: { subscription_tier: 'Premium' } }, now)).toBe('Premium')
  })

  it('upgrades ambiguous SuperGrokPro only with fresh 4.5 Responses evidence', () => {
    const credentials = { subscription_tier: 'SuperGrokPro' }
    const quota = { model: 'xai/grok-4.5', requests: { limit: 8300 }, last_headers_seen_at: '2026-11-19T09:00:00Z' }
    expect(getGrokAccountPlan({ credentials, extra: { grok_usage_snapshot: quota } }, now)).toBe('SuperGrok Heavy')
    expect(getGrokAccountPlan({ credentials, extra: { grok_usage_snapshot: quota } }, now + 25 * 60 * 60_000)).toBe('SuperGrok')
    expect(getGrokAccountPlan({ credentials, extra: { grok_usage_snapshot: { ...quota, model: 'grok-4.3' } } }, now)).toBe('SuperGrok')
    expect(getGrokAccountPlan({ credentials, extra: { grok_usage_snapshot: { plan_from_45_responses: 'SuperGrok Heavy', plan_from_45_responses_at: quota.last_headers_seen_at } } }, now)).toBe('SuperGrok Heavy')
  })
})

describe('buildOpenAIUsageRefreshKey', () => {
  it('会在 codex 快照变化时生成不同 key', () => {
    const base = {
      id: 1,
      platform: 'openai',
      type: 'oauth',
      updated_at: '2026-03-07T10:00:00Z',
      last_used_at: '2026-03-07T09:59:00Z',
      extra: {
        codex_usage_updated_at: '2026-03-07T10:00:00Z',
        codex_5h_used_percent: 0,
        codex_7d_used_percent: 0
      }
    } as any

    const next = {
      ...base,
      extra: {
        ...base.extra,
        codex_usage_updated_at: '2026-03-07T10:01:00Z',
        codex_5h_used_percent: 100
      }
    }

    expect(buildOpenAIUsageRefreshKey(base)).not.toBe(buildOpenAIUsageRefreshKey(next))
  })

  it('会在 last_used_at 变化时生成不同 key', () => {
    const base = {
      id: 3,
      platform: 'openai',
      type: 'oauth',
      updated_at: '2026-03-07T10:00:00Z',
      last_used_at: '2026-03-07T10:00:00Z',
      extra: {
        codex_usage_updated_at: '2026-03-07T10:00:00Z',
        codex_5h_used_percent: 12,
        codex_7d_used_percent: 24
      }
    } as any

    const next = {
      ...base,
      last_used_at: '2026-03-07T10:02:00Z'
    }

    expect(buildOpenAIUsageRefreshKey(base)).not.toBe(buildOpenAIUsageRefreshKey(next))
  })

  it('非 OpenAI OAuth 账号返回空 key', () => {
    expect(buildOpenAIUsageRefreshKey({
      id: 2,
      platform: 'anthropic',
      type: 'oauth',
      updated_at: '2026-03-07T10:00:00Z',
      last_used_at: '2026-03-07T10:00:00Z',
      extra: {}
    } as any)).toBe('')
  })
})
