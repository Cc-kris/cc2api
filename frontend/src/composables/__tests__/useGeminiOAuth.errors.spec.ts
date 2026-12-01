import { describe, expect, it, vi } from 'vitest'
import { useGeminiOAuth } from '../useGeminiOAuth'

const { generateAuthUrl, showError } = vi.hoisted(() => ({
  generateAuthUrl: vi.fn(),
  showError: vi.fn()
}))

vi.mock('@/api/admin', () => ({ adminAPI: { gemini: { generateAuthUrl } } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

describe('Gemini authorization URL errors', () => {
  it.each([
    {
      source: 'backend message',
      rejection: { status: 400, message: 'Selected proxy is unavailable' },
      expected: 'Selected proxy is unavailable'
    },
    {
      source: 'legacy response detail',
      rejection: { response: { data: { detail: 'OAuth is not configured' } } },
      expected: 'OAuth is not configured'
    },
    {
      source: 'no displayable error',
      rejection: {},
      expected: 'admin.accounts.oauth.gemini.failedToGenerateUrl'
    }
  ])('sets inline and toast copy for $source', async ({ rejection, expected }) => {
    showError.mockClear()
    generateAuthUrl.mockRejectedValueOnce(rejection)
    const oauth = useGeminiOAuth()

    expect(await oauth.generateAuthUrl(null)).toBe(false)
    expect(oauth.error.value).toBe(expected)
    expect(showError).toHaveBeenCalledTimes(1)
    expect(showError).toHaveBeenCalledWith(expected)
    expect(oauth.loading.value).toBe(false)
    expect(oauth.authUrl.value).toBe('')
  })
})
