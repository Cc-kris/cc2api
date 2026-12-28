import { shallowRef } from 'vue'
import builtinCatalog from './platformCatalog.builtin.json'

/**
 * Backend-owned platform metadata, generated into platformCatalog.builtin.json.
 * Selectors derive their options from this catalog; unknown values remain valid
 * for historical API responses and are handled by the callers' fallbacks.
 */

export type PlatformGateway = 'anthropic' | 'openai' | 'gemini' | 'antigravity' | 'none'

export type MultiProtocolKey = 'chat_completions' | 'responses' | 'anthropic'

export interface MultiProtocolRule {
  pattern: string
  protocol: MultiProtocolKey
  protocols?: MultiProtocolKey[]
}

export interface MultiProtocolMode {
  mode: string
  base_urls: Partial<Record<MultiProtocolKey, string>>
  protocol_rules?: MultiProtocolRule[]
}

export interface MultiProtocolSpec {
  default_mode: string
  routing: 'by_inbound' | 'by_model'
  responses_path?: string
  model_catalog?: boolean
  modes: MultiProtocolMode[]
}

export interface PlatformSpec {
  id: string
  display_name: string
  gateway: PlatformGateway
  cn_provider: boolean
  litellm_provider?: string
  group_platform: boolean
  quota_platform: boolean
  multi_protocol?: MultiProtocolSpec
}

export interface PlatformCatalog {
  platforms: PlatformSpec[]
}

export const BUILTIN_PLATFORM_CATALOG = builtinCatalog as PlatformCatalog

const catalogState = shallowRef<PlatformCatalog>(BUILTIN_PLATFORM_CATALOG)

/** Replace the catalog in tests, for example to model a newly registered provider. */
export function setPlatformCatalog(catalog: PlatformCatalog): void {
  catalogState.value = catalog
}

export function resetPlatformCatalog(): void {
  catalogState.value = BUILTIN_PLATFORM_CATALOG
}

/** All concrete platforms in backend display order. */
export function listPlatforms(): PlatformSpec[] {
  return catalogState.value.platforms
}

export function listPlatformIds(): string[] {
  return listPlatforms().map(spec => spec.id)
}

export function listGroupPlatforms(): PlatformSpec[] {
  return listPlatforms().filter(spec => spec.group_platform)
}

export function listGroupPlatformIds(): string[] {
  return listGroupPlatforms().map(spec => spec.id)
}

export function listQuotaPlatforms(): PlatformSpec[] {
  return listPlatforms().filter(spec => spec.quota_platform)
}

export function listQuotaPlatformIds(): string[] {
  return listQuotaPlatforms().map(spec => spec.id)
}

export function getPlatformSpec(platform: string | null | undefined): PlatformSpec | undefined {
  if (!platform) return undefined
  return listPlatforms().find(spec => spec.id === platform)
}

export function isKnownPlatform(platform: string | null | undefined): boolean {
  return getPlatformSpec(platform) !== undefined
}

/** 与后端 buildUpstreamModelsRequest 支持的平台保持一致。 */
export function supportsUpstreamModelSync(platform: string | null | undefined): boolean {
  const spec = getPlatformSpec(platform?.trim().toLowerCase())
  if (!spec) return false
  return ['anthropic', 'openai', 'gemini', 'antigravity', 'grok'].includes(spec.id)
}

/** 清单中声明了定价目录 provider 的平台才支持同步定价模型。 */
export function supportsPricingModelSync(platform: string | null | undefined): boolean {
  return !!getPlatformSpec(platform?.trim().toLowerCase())?.litellm_provider?.trim()
}

/** 与后端 supportedChannelWebSearchPlatforms 保持 1:1 一致的渠道级 Web Search 模拟平台白名单。 */
export const SUPPORTED_CHANNEL_WEB_SEARCH_PLATFORMS = ['anthropic', 'openai'] as const
export type ChannelWebSearchPlatform = (typeof SUPPORTED_CHANNEL_WEB_SEARCH_PLATFORMS)[number]

const SUPPORTED_CHANNEL_WEB_SEARCH_PLATFORM_SET: ReadonlySet<string> = new Set(
  SUPPORTED_CHANNEL_WEB_SEARCH_PLATFORMS
)

export function supportsChannelWebSearchEmulation(
  platform: string | null | undefined
): platform is ChannelWebSearchPlatform {
  const normalized = platform?.trim().toLowerCase()
  if (!normalized || !SUPPORTED_CHANNEL_WEB_SEARCH_PLATFORM_SET.has(normalized)) return false
  return getPlatformSpec(normalized) !== undefined
}

export function isGroupPlatform(platform: string | null | undefined): boolean {
  return getPlatformSpec(platform)?.group_platform === true
}

export function isQuotaPlatform(platform: string | null | undefined): boolean {
  return getPlatformSpec(platform)?.quota_platform === true
}

/** Catalog display name, with the original ID (or API for an empty ID) as fallback. */
export function platformLabel(platform: string | null | undefined): string {
  if (platform === 'composite') return 'Composite'
  return getPlatformSpec(platform)?.display_name ?? (platform || 'API')
}

export const platformDisplayName = platformLabel

export function platformUsesGateway(platform: string | null | undefined, gateway: PlatformGateway): boolean {
  return getPlatformSpec(platform)?.gateway === gateway
}

export function getPlatformMultiProtocol(platform: string | null | undefined): MultiProtocolSpec | undefined {
  return getPlatformSpec(platform)?.multi_protocol
}

export function getPlatformDefaultMode(platform: string | null | undefined): string {
  return getPlatformMultiProtocol(platform)?.default_mode ?? ''
}

export function getPlatformModeSpec(platform: string | null | undefined, mode?: string): MultiProtocolMode | undefined {
  const mp = getPlatformMultiProtocol(platform)
  if (!mp || mp.modes.length === 0) return undefined
  if (mode) {
    const exact = mp.modes.find(item => item.mode === mode)
    if (exact) return exact
  }
  return mp.modes.find(item => item.mode === mp.default_mode) ?? mp.modes[0]
}

export function getPlatformModeBaseURLs(platform: string | null | undefined, mode?: string): Partial<Record<MultiProtocolKey, string>> {
  return getPlatformModeSpec(platform, mode)?.base_urls ?? {}
}
