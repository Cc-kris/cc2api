import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import MCPView from '../MCPView.vue'
import type { MCPGrant } from '@/api/mcp'

const { getConnectionConfig, listGrants, revokeGrant, showSuccess, copyToClipboard } = vi.hoisted(() => ({
  getConnectionConfig: vi.fn(),
  listGrants: vi.fn(),
  revokeGrant: vi.fn(),
  showSuccess: vi.fn(),
  copyToClipboard: vi.fn()
}))

vi.mock('@/api/mcp', () => ({ mcpAPI: { getConnectionConfig, listGrants, revokeGrant } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess }) }))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard }) }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: Record<string, unknown>) => params ? `${key}:${JSON.stringify(params)}` : key
  })
}))
vi.mock('@/utils/format', () => ({ formatDate: (value: string) => value }))

const longClientID = 'mcp_client_' + 'a'.repeat(22) + '.' + 'b'.repeat(160) + '.' + 'c'.repeat(43)
const longGrantID = 'grant_' + '9'.repeat(64)

const item: MCPGrant = {
  id: longGrantID,
  client_id: longClientID,
  client_name: 'Desktop assistant',
  scope: 'user',
  read_only: true,
  created_at: '2026-10-28T00:00:00Z',
  expires_at: '2099-01-01T00:00:00Z',
  last_used_at: null,
  revoked_at: null,
  invalidated: false
}

function render() {
  return mount(MCPView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        Icon: true,
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show" data-testid="revoke-dialog"><slot /><slot name="footer" /></div>'
        }
      }
    }
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  getConnectionConfig.mockResolvedValue({ resource: 'https://mcp.example.com/api/v1/mcp' })
  listGrants.mockResolvedValue([])
  revokeGrant.mockResolvedValue({ revoked: true })
})

describe('MCPView', () => {
  it('shows server connection config and copies only the server resource', async () => {
    const wrapper = render()
    await flushPromises()
    expect(getConnectionConfig).toHaveBeenCalledWith(expect.objectContaining({ signal: expect.any(AbortSignal) }))
    expect(listGrants).toHaveBeenCalledWith(expect.objectContaining({ signal: expect.any(AbortSignal) }))
    expect((wrapper.get('#mcp-endpoint').element as HTMLInputElement).value).toBe('https://mcp.example.com/api/v1/mcp')
    await wrapper.get('[data-testid="copy-endpoint"]').trigger('click')
    expect(copyToClipboard).toHaveBeenCalledWith('https://mcp.example.com/api/v1/mcp')
    expect(wrapper.text()).not.toContain('static token')
  })

  it('never guesses URL when config fails while keeping grants revocable', async () => {
    getConnectionConfig
      .mockRejectedValueOnce({ message: 'MCP public URL is not configured correctly' })
      .mockResolvedValueOnce({ resource: 'https://mcp.example.com/api/v1/mcp' })
    listGrants.mockResolvedValue([item])
    const wrapper = render()
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('MCP public URL is not configured correctly')
    expect((wrapper.get('#mcp-endpoint').element as HTMLInputElement).value).toBe('')
    expect((wrapper.get('[data-testid="copy-endpoint"]').element as HTMLButtonElement).disabled).toBe(true)
    expect(wrapper.find(`[data-grant-id="${longGrantID}"] button`).exists()).toBe(true)
    await wrapper.get('[data-testid="retry-connection"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect((wrapper.get('#mcp-endpoint').element as HTMLInputElement).value).toBe('https://mcp.example.com/api/v1/mcp')
    expect((wrapper.get('[data-testid="copy-endpoint"]').element as HTMLButtonElement).disabled).toBe(false)
    expect(listGrants).toHaveBeenCalledTimes(1)
  })

  it('disables URL copying while configuration is loading independently from grants', async () => {
    let resolveConfig!: (value: { resource: string }) => void
    getConnectionConfig.mockReturnValueOnce(new Promise<{ resource: string }>(resolve => { resolveConfig = resolve }))
    const wrapper = render()
    await flushPromises()
    expect(wrapper.text()).toContain('mcp.empty')
    expect((wrapper.get('[data-testid="copy-endpoint"]').element as HTMLButtonElement).disabled).toBe(true)
    resolveConfig({ resource: 'https://configured.example.com/api/v1/mcp' })
    await flushPromises()
    expect((wrapper.get('#mcp-endpoint').element as HTMLInputElement).value).toBe('https://configured.example.com/api/v1/mcp')
  })

  it('truncates long client and grant IDs with full title attributes and escapes untrusted names', async () => {
    listGrants.mockResolvedValue([
      { ...item, client_name: '<script>alert(1)</script>' },
      { ...item, id: 'grant-2', scope: 'admin', read_only: false }
    ])
    const wrapper = render()
    await flushPromises()
    const row = wrapper.get(`[data-grant-id="${longGrantID}"]`)
    expect(row.get('[data-testid="grant-client-name"]').text()).toBe('<script>alert(1)</script>')
    expect(row.find('[data-testid="grant-client-name"] script').exists()).toBe(false)

    const clientIdEl = row.get('[data-testid="grant-client-id"]')
    expect(clientIdEl.classes()).toContain('truncate')
    expect(clientIdEl.attributes('title')).toBe(longClientID)

    const grantIdEl = row.get('[data-testid="grant-id"]')
    expect(grantIdEl.classes()).toContain('truncate')
    expect(grantIdEl.attributes('title')).toBe(longGrantID)

    expect(wrapper.get('[data-grant-id="grant-2"]').text()).toContain('mcp.adminScope')
    expect(wrapper.get('[data-grant-id="grant-2"]').text()).toContain('mcp.readWrite')
  })

  it('keeps loading failures visible and can refresh', async () => {
    listGrants.mockRejectedValueOnce({ message: 'Service unavailable' }).mockResolvedValueOnce([item])
    const wrapper = render()
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('Service unavailable')
    await wrapper.get('[data-testid="refresh-grants"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.find(`[data-grant-id="${longGrantID}"]`).exists()).toBe(true)
  })

  it('revokes only after confirmation and updates the application state when revoked is true', async () => {
    listGrants.mockResolvedValue([item])
    const wrapper = render()
    await flushPromises()
    await wrapper.get(`[data-grant-id="${longGrantID}"] button`).trigger('click')
    expect(revokeGrant).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="confirm-revoke"]').trigger('click')
    await flushPromises()
    expect(revokeGrant).toHaveBeenCalledWith(item.id)
    expect(wrapper.get(`[data-grant-id="${longGrantID}"]`).text()).toContain('mcp.revoked')
    expect(wrapper.find(`[data-grant-id="${longGrantID}"] button`).exists()).toBe(false)
    expect(showSuccess).toHaveBeenCalledWith('mcp.revokeSuccess')
  })

  it.each([
    { revoked: false },
    {}
  ])('keeps the grant active when revoke returns unexpected payload: %j', async (payload) => {
    listGrants.mockResolvedValue([item])
    revokeGrant.mockResolvedValueOnce(payload)
    const wrapper = render()
    await flushPromises()
    await wrapper.get(`[data-grant-id="${longGrantID}"] button`).trigger('click')
    await wrapper.get('[data-testid="confirm-revoke"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('mcp.revokeFailed')
    expect(wrapper.get(`[data-grant-id="${longGrantID}"]`).text()).toContain('mcp.active')
    expect(wrapper.find('[data-testid="confirm-revoke"]').exists()).toBe(true)
    expect(showSuccess).not.toHaveBeenCalled()
  })

  it('keeps the revoke dialog and grant active when revocation fails', async () => {
    listGrants.mockResolvedValue([item])
    revokeGrant.mockRejectedValue({ message: 'Try again later' })
    const wrapper = render()
    await flushPromises()
    await wrapper.get(`[data-grant-id="${longGrantID}"] button`).trigger('click')
    await wrapper.get('[data-testid="confirm-revoke"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toBe('Try again later')
    expect(wrapper.get(`[data-grant-id="${longGrantID}"]`).text()).toContain('mcp.active')
    expect(wrapper.find('[data-testid="confirm-revoke"]').exists()).toBe(true)
  })

  it('shows invalidated and expired grants as inactive while allowing revocation', async () => {
    listGrants.mockResolvedValue([
      { ...item, invalidated: true },
      { ...item, id: 'grant-2', expires_at: '2000-01-01T00:00:00Z' }
    ])
    const wrapper = render()
    await flushPromises()
    expect(wrapper.get(`[data-grant-id="${longGrantID}"]`).text()).toContain('mcp.invalidated')
    expect(wrapper.get('[data-grant-id="grant-2"]').text()).toContain('mcp.expired')
    expect(wrapper.find(`[data-grant-id="${longGrantID}"] button`).exists()).toBe(true)
  })
})
