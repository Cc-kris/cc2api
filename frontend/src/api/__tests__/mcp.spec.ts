import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import axios, { AxiosError, type AxiosResponse } from 'axios'

vi.mock('@/i18n', () => ({
  getLocale: () => 'en'
}))

const mockRefreshAuthTokens = vi.fn()
vi.mock('@/api/tokenRefresh', () => ({
  refreshAuthTokens: (...args: unknown[]) => mockRefreshAuthTokens(...args)
}))

describe('mcpAPI HTTP contracts and abort/401 hardening', () => {
  beforeEach(() => {
    localStorage.clear()
    sessionStorage.clear()
    mockRefreshAuthTokens.mockReset()
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('does not inject timezone on MCP GET requests and forwards AbortSignal', async () => {
    const { apiClient } = await import('@/api/client')
    const { mcpAPI } = await import('@/api/mcp')

    const adapter = vi.fn().mockImplementation(async (config) => ({
      status: 200,
      statusText: 'OK',
      headers: {},
      config,
      data: { code: 0, message: 'ok', data: {} }
    }))
    apiClient.defaults.adapter = adapter

    const controller = new AbortController()
    await mcpAPI.getConnectionConfig({ signal: controller.signal })
    await mcpAPI.listGrants({ signal: controller.signal })
    const authReq = {
      response_type: 'code',
      client_id: 'mcp_client_abc',
      redirect_uri: 'https://client.example.com/cb',
      code_challenge: 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
      code_challenge_method: 'S256',
      resource: 'https://api.example.com/api/v1/mcp'
    }
    await mcpAPI.previewAuthorization(authReq, { signal: controller.signal })

    expect(adapter).toHaveBeenCalledTimes(3)
    for (const [config] of adapter.mock.calls) {
      expect(config.params?.timezone).toBeUndefined()
      expect(config.signal).toBe(controller.signal)
    }
    expect(adapter.mock.calls[2][0].params).toEqual(authReq)
  })

  it('returns the raw revoked payload from revokeGrant', async () => {
    const { apiClient } = await import('@/api/client')
    const { mcpAPI } = await import('@/api/mcp')

    apiClient.defaults.adapter = vi.fn().mockResolvedValue({
      status: 200,
      statusText: 'OK',
      headers: {},
      config: {},
      data: { code: 0, message: 'ok', data: { revoked: true } }
    })

    await expect(mcpAPI.revokeGrant('grant/1')).resolves.toEqual({ revoked: true })
    expect((apiClient.defaults.adapter as ReturnType<typeof vi.fn>).mock.calls[0][0].url)
      .toBe('/user/mcp/grants/grant%2F1')
  })

  it('never silently refreshes or replays POST /user/mcp/authorize on 401', async () => {
    localStorage.setItem('auth_token', 'expired-token')
    localStorage.setItem('refresh_token', 'valid-refresh')

    const { apiClient } = await import('@/api/client')
    const { mcpAPI } = await import('@/api/mcp')

    const adapter = vi.fn().mockImplementation(async (config) => {
      throw new AxiosError('Unauthorized', 'ERR_BAD_REQUEST', config, undefined, {
        status: 401,
        statusText: 'Unauthorized',
        headers: {},
        config,
        data: { code: 401, message: 'Token expired' }
      } as AxiosResponse)
    })
    apiClient.defaults.adapter = adapter

    await expect(mcpAPI.authorize({
      authorization: {
        response_type: 'code',
        client_id: 'mcp_client_abc',
        redirect_uri: 'https://client.example.com/cb',
        code_challenge: 'E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM',
        code_challenge_method: 'S256',
        resource: 'https://api.example.com/api/v1/mcp'
      },
      approved: true,
      scope: 'user',
      read_only: true
    })).rejects.toMatchObject({ status: 401 })

    expect(mockRefreshAuthTokens).not.toHaveBeenCalled()
    expect(adapter).toHaveBeenCalledTimes(1)
  })

  it('does not replay an aborted request after a pending 401 refresh resolves', async () => {
    localStorage.setItem('auth_token', 'expired-token')
    localStorage.setItem('refresh_token', 'valid-refresh')

    const { apiClient } = await import('@/api/client')

    let resolveRefresh!: (tokens: { access_token: string }) => void
    let notifyRefreshStarted!: () => void
    const refreshStarted = new Promise<void>((resolve) => { notifyRefreshStarted = resolve })
    mockRefreshAuthTokens.mockImplementationOnce(() => {
      notifyRefreshStarted()
      return new Promise((resolve) => { resolveRefresh = resolve })
    })

    const adapter = vi.fn().mockImplementation(async (config) => {
      throw new AxiosError('Unauthorized', 'ERR_BAD_REQUEST', config, undefined, {
        status: 401,
        statusText: 'Unauthorized',
        headers: {},
        config,
        data: { code: 401, message: 'Token expired' }
      } as AxiosResponse)
    })
    apiClient.defaults.adapter = adapter

    const controller = new AbortController()
    const pending = apiClient.post('/user/mcp/authorize', { approved: true }, { signal: controller.signal })
    await refreshStarted
    controller.abort()
    resolveRefresh({ access_token: 'new-token' })

    await expect(pending).rejects.toSatisfy((err: unknown) => axios.isCancel(err))
    expect(adapter).toHaveBeenCalledTimes(1)
  })
})
