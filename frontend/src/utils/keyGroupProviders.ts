import type { GroupPlatform } from '@/types'

type ProviderGroup = { id: number; platform: GroupPlatform }
export type KeyGroupProvider = 'anthropic' | 'openai' | 'domestic' | 'other'

/** Classify by platform, never by a user-controlled group name. */
export function getKeyGroupProvider(platform: GroupPlatform): KeyGroupProvider {
  if (platform === 'anthropic') return 'anthropic'
  if (platform === 'openai') return 'openai'
  if (['kimi', 'zhipu', 'deepseek', 'minimax'].includes(platform)) return 'domestic'
  return 'other'
}

export function keyGroupProviders(groups: readonly ProviderGroup[]): KeyGroupProvider[] {
  return [...new Set(groups.map(group => getKeyGroupProvider(group.platform)))]
}

export function filterKeyGroupsByProvider<T extends ProviderGroup>(
  groups: readonly T[], provider: KeyGroupProvider | ''
): T[] {
  return groups.filter(group => !provider || getKeyGroupProvider(group.platform) === provider)
}

export function validKeyGroupForProvider(
  groups: readonly ProviderGroup[], provider: KeyGroupProvider | '', groupId: number | null
): number | null {
  if (groupId === null) return null
  return filterKeyGroupsByProvider(groups, provider).some(group => group.id === groupId) ? groupId : null
}
