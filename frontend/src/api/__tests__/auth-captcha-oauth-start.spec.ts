import { beforeEach, describe, expect, it, vi } from 'vitest'

const post = vi.hoisted(() => vi.fn())

vi.mock('@/api/client', () => ({
  apiClient: { post }
}))

import {
  buildOAuthLoginStartURL,
  startOAuthLogin,
  type OAuthLoginStart
} from '@/api/auth'

describe('OAuth captcha start API', () => {
  beforeEach(() => {
    post.mockReset()
  })

  it('posts Tencent captcha proof and preserves OAuth query parameters', async () => {
    const request: OAuthLoginStart = {
      provider: 'github',
      params: { redirect: '/dashboard', aff_code: 'AFF123' }
    }
    const proof = {
      tencent_captcha_ticket: 'ticket',
      tencent_captcha_randstr: '@rand'
    }
    post.mockResolvedValue({ data: { authorize_url: 'https://github.com/login/oauth/authorize' } })

    await expect(startOAuthLogin(request, proof)).resolves.toEqual({
      authorize_url: 'https://github.com/login/oauth/authorize'
    })
    expect(post).toHaveBeenCalledWith('/auth/oauth/github/start', proof, {
      params: request.params
    })
  })

  it('posts Aliyun captcha proof via turnstile_token for DingTalk and OIDC', async () => {
    const request: OAuthLoginStart = {
      provider: 'dingtalk',
      params: { redirect: '/dashboard' }
    }
    const proof = {
      turnstile_token: 'aliyun-verify-param'
    }
    post.mockResolvedValue({ data: { authorize_url: 'https://login.dingtalk.com/oauth2/auth' } })

    await expect(startOAuthLogin(request, proof)).resolves.toEqual({
      authorize_url: 'https://login.dingtalk.com/oauth2/auth'
    })
    expect(post).toHaveBeenCalledWith('/auth/oauth/dingtalk/start', proof, {
      params: request.params
    })
  })

  it('builds the legacy GET start URL when action captcha is disabled', () => {
    expect(buildOAuthLoginStartURL({
      provider: 'wechat',
      params: { mode: 'open', redirect: '/billing?plan=pro' }
    })).toBe('/api/v1/auth/oauth/wechat/start?mode=open&redirect=%2Fbilling%3Fplan%3Dpro')
  })
})
