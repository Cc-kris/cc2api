import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { GROUP_PLATFORM_OPTIONS } from '@/constants/platforms'

const readSource = (relativePath: string) => readFileSync(resolve(process.cwd(), relativePath), 'utf8')

describe('Grok admin configuration flow', () => {
  it('exposes Grok in group creation and filtering', () => {
    const source = readSource('src/views/admin/GroupsView.vue')

    expect(GROUP_PLATFORM_OPTIONS.map(option => option.value)).toContain('grok')
    expect(source).toContain('const platformOptions = computed(() => GROUP_PLATFORM_OPTIONS);')
    expect(source).toContain('...GROUP_PLATFORM_OPTIONS')
  })

  it('exposes Grok as a channel platform for mapping and pricing', () => {
    const source = readSource('src/views/admin/ChannelsView.vue')

    expect(GROUP_PLATFORM_OPTIONS.map(option => option.value)).toContain('grok')
    expect(source).toMatch(/const platformOrder = computed<GroupPlatform\[\]>\(\(\) =>\s*listGroupPlatforms/)
  })

  it('allows live upstream model synchronization for registered platforms', () => {
    const source = readSource('src/components/account/ModelWhitelistSelector.vue')

    expect(source).toContain("isKnownPlatform(platform.toLowerCase())")
  })
})
