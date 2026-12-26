export interface CodexModelsManifestResult {
  content: string
  modelCount: number
  responseBytes: number
}

const DEFAULT_CODEX_CLIENT_VERSION = '0.158.0'

function normalizeCodexBaseUrl(baseUrl: string): string {
  const fallback = typeof window !== 'undefined' ? window.location.origin : ''
  const value = (baseUrl || fallback).trim().replace(/\/+$/, '')
  if (!value) return '/v1'
  return /\/v1$/i.test(value) ? value : `${value}/v1`
}

function normalizeCodexRootUrl(baseUrl: string): string {
  const fallback = typeof window !== 'undefined' ? window.location.origin : ''
  return (baseUrl || fallback).trim().replace(/\/+$/, '').replace(/\/v1$/i, '')
}

export function buildCodexModelCatalogUrl(baseUrl: string): string {
  const root = normalizeCodexRootUrl(baseUrl)
  return `${root}/backend-api/codex/models`
}

export function buildCodexModelsManifestUrl(
  baseUrl: string,
  clientVersion = DEFAULT_CODEX_CLIENT_VERSION
): string {
  const params = new URLSearchParams({ client_version: clientVersion })
  return `${normalizeCodexBaseUrl(baseUrl)}/models?${params.toString()}`
}

function isCodexModelsManifest(value: unknown): value is { models: unknown[] } {
  return typeof value === 'object' && value !== null && Array.isArray((value as { models?: unknown }).models)
}

export async function fetchCodexModelsManifest(
  baseUrl: string,
  apiKey: string,
  signal?: AbortSignal
): Promise<CodexModelsManifestResult> {
  const response = await fetch(buildCodexModelsManifestUrl(baseUrl), {
    method: 'GET',
    headers: {
      Accept: 'application/json',
      Authorization: `Bearer ${apiKey}`
    },
    cache: 'no-store',
    signal
  })

  if (!response.ok) {
    throw new Error(`Codex models request failed with status ${response.status}`)
  }

  const rawText = typeof response.text === 'function'
    ? await response.text()
    : JSON.stringify(await response.json())
  const responseBytes = new TextEncoder().encode(rawText).byteLength
  const payload: unknown = JSON.parse(rawText)
  if (!isCodexModelsManifest(payload)) {
    throw new Error('Codex models response is not a valid manifest')
  }

  return {
    content: JSON.stringify(payload, null, 2),
    modelCount: payload.models.length,
    responseBytes
  }
}
