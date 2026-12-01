import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'
import { CONCRETE_PLATFORM_OPTIONS, GROUP_PLATFORM_OPTIONS } from '@/constants/platforms'

const readSource = (path: string) => readFileSync(resolve(path), 'utf8')

describe('admin platform filter coverage', () => {
  it('uses catalog options for account and group filters', () => {
    const source = readSource('src/components/admin/account/AccountTableFilters.vue')
    expect(source).toContain('...CONCRETE_PLATFORM_OPTIONS')
    expect(CONCRETE_PLATFORM_OPTIONS.map(option => option.value)).toEqual(
      expect.arrayContaining(['seedace', 'ollama'])
    )
    expect(GROUP_PLATFORM_OPTIONS.map(option => option.value)).not.toContain('ollama')
  })

  it('normalizes group platform labels before rendering them', () => {
    const source = readSource('src/views/admin/GroupsView.vue')
    const locale = readSource('src/i18n/locales/zh.ts')
    expect(source).toContain('const groupPlatformValue = (value: unknown): GroupPlatform | undefined')
    expect(source).toContain('{{ groupPlatformLabel(value) }}')
    expect(locale).toContain("grok: 'Grok'")
  })
})
