import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import {
  getPlatformDefaultMode,
  getPlatformModeBaseURLs,
  getPlatformMultiProtocol,
  listGroupPlatformIds,
  listPlatformIds,
  listQuotaPlatformIds,
  platformLabel,
} from '@/constants/platformCatalog'
import { platformBadgeClass, platformTextClass } from '@/utils/platformColors'
import { PROVIDERS } from '@/constants/channelMonitor'
import { getModelsByPlatform } from '@/composables/useModelWhitelist'

const newPlatforms = ['minimax', 'command_code', 'cline', 'typesafe', 'opencode_go'] as const

describe('V11 5 new platforms integration', () => {
  it('registers all 15 concrete platforms and 14 group/quota platforms', () => {
    expect(listPlatformIds()).toHaveLength(15)
    expect(listGroupPlatformIds()).toHaveLength(14)
    expect(listQuotaPlatformIds()).toHaveLength(14)
    for (const id of newPlatforms) {
      expect(listPlatformIds()).toContain(id)
      expect(listGroupPlatformIds()).toContain(id)
      expect(listQuotaPlatformIds()).toContain(id)
    }
  })

  it('assigns non-neutral palettes, labels, and dedicated SVG icons to all 5 new platforms', () => {
    const expectedLabels: Record<(typeof newPlatforms)[number], string> = {
      minimax: 'MiniMax',
      command_code: 'Command Code',
      cline: 'Cline',
      typesafe: 'TypeSafe / Jev',
      opencode_go: 'OpenCode',
    }
    for (const id of newPlatforms) {
      expect(platformLabel(id)).toBe(expectedLabels[id])
      expect(platformBadgeClass(id)).not.toContain('text-neutral-600')
      expect(platformTextClass(id)).not.toContain('text-neutral-600')
      const wrapper = mount(PlatformIcon, { props: { platform: id } })
      const html = wrapper.html()
      // Fallback globe path starts with M12 2C6.48 2 2 6.48 2 12s4.48 10 10 10
      expect(html).not.toContain('M12 2C6.48 2 2 6.48 2 12')
    }
  })

  it('exposes multi_protocol metadata and avoids Claude model fallback', () => {
    expect(getPlatformDefaultMode('opencode_go')).toBe('go')
    expect(getPlatformModeBaseURLs('opencode_go', 'go').anthropic).toBe('https://opencode.ai/zen/go')
    expect(getPlatformModeBaseURLs('opencode_go', 'zen').anthropic).toBe('https://opencode.ai/zen')
    expect(getPlatformMultiProtocol('command_code')?.model_catalog).toBe(true)
    expect(Object.keys(getPlatformModeBaseURLs('cline', 'payg'))).toEqual(['chat_completions'])

    expect(getModelsByPlatform('opencode_go')).toEqual([])
    expect(getModelsByPlatform('command_code')).toEqual([])
    expect(getModelsByPlatform('cline')).toEqual([])
    expect(getModelsByPlatform('typesafe')).toEqual(['jev-latest'])
    expect(getModelsByPlatform('minimax')).toContain('MiniMax-M2.7')
  })

  it('includes minimax and opencode_go in channel monitor providers', () => {
    expect(PROVIDERS).toContain('minimax')
    expect(PROVIDERS).toContain('opencode_go')
    expect(PROVIDERS).not.toContain('cline')
    expect(PROVIDERS).not.toContain('command_code')
    expect(PROVIDERS).not.toContain('typesafe')
  })
})
