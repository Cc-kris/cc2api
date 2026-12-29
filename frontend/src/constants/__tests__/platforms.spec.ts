import { afterEach, describe, expect, it } from 'vitest'
import { computed } from 'vue'
import { CONCRETE_PLATFORM_OPTIONS, GROUP_PLATFORM_OPTIONS } from '@/constants/platforms'
import {
  BUILTIN_PLATFORM_CATALOG,
  isKnownPlatform,
  listGroupPlatformIds,
  listPlatformIds,
  platformLabel,
  resetPlatformCatalog,
  setPlatformCatalog,
  type PlatformCatalog
} from '@/constants/platformCatalog'
import { platformBadgeClass, platformTextClass, platformLabel as colorPlatformLabel, platformBorderClass } from '@/utils/platformColors'

const concretePlatforms = [
  'anthropic', 'openai', 'gemini', 'antigravity', 'grok',
  'seedace', 'ollama', 'kimi', 'zhipu', 'deepseek',
  'minimax', 'command_code', 'cline', 'typesafe', 'opencode_go'
]
const groupPlatforms = concretePlatforms.filter(platform => platform !== 'ollama')

describe('platform option catalogs', () => {
  it('exposes account platforms but filters ollama out of group options', () => {
    expect(listPlatformIds()).toEqual(concretePlatforms)
    expect(CONCRETE_PLATFORM_OPTIONS.map(option => option.value)).toEqual(concretePlatforms)
    expect(listGroupPlatformIds()).toEqual(groupPlatforms)
    expect(GROUP_PLATFORM_OPTIONS.map(option => option.value)).toEqual(groupPlatforms)
    expect(isKnownPlatform('ollama')).toBe(true)
    expect(isKnownPlatform('composite')).toBe(false)
  })

  it('uses catalog names and special or unknown fallbacks', () => {
    expect(platformLabel('zhipu')).toBe('智谱')
    expect(colorPlatformLabel('zhipu')).toBe('智谱')
    expect(platformLabel('composite')).toBe('Composite')
    expect(platformLabel('')).toBe('API')
    expect(platformLabel('unregistered')).toBe('unregistered')
  })

  it('uses neutral colors for platforms without a dedicated palette', () => {
    expect(platformBadgeClass('future-provider')).toContain('text-neutral-600')
    expect(platformBadgeClass('future-provider')).not.toContain('primary')
    expect(platformTextClass('future-provider')).toContain('text-neutral-600')
  })

  it('uses the local cyan palette for composite groups', () => {
    expect(platformBadgeClass('composite')).toContain('text-cyan-600')
    expect(platformBadgeClass('composite')).toContain('bg-cyan-500/10')
    expect(platformBorderClass('composite')).toContain('border-cyan-500/20')
    expect(platformTextClass('composite')).toContain('text-cyan-600')
  })
})

describe('newly registered catalog platform', () => {
  afterEach(() => resetPlatformCatalog())

  const withNewProvider: PlatformCatalog = {
    platforms: [
      ...BUILTIN_PLATFORM_CATALOG.platforms,
      {
        id: 'test_provider',
        display_name: 'Test Provider',
        gateway: 'openai',
        cn_provider: false,
        group_platform: true,
        quota_platform: true
      }
    ]
  }

  it('updates all options and labels reactively', () => {
    const values = computed(() => GROUP_PLATFORM_OPTIONS.map(option => option.value))
    setPlatformCatalog(withNewProvider)

    expect(CONCRETE_PLATFORM_OPTIONS.map(option => option.value)).toEqual([...concretePlatforms, 'test_provider'])
    expect(values.value).toEqual([...groupPlatforms, 'test_provider'])
    expect(platformLabel('test_provider')).toBe('Test Provider')
    expect(colorPlatformLabel('test_provider')).toBe('Test Provider')
    expect(isKnownPlatform('test_provider')).toBe(true)

    resetPlatformCatalog()
    expect(values.value).toEqual(groupPlatforms)
  })
})
