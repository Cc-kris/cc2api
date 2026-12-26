import { describe, expect, it } from 'vitest'
import {
  filterKeyGroupsByProvider, getKeyGroupProvider, keyGroupProviders, validKeyGroupForProvider
} from '../keyGroupProviders'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import de from '@/i18n/locales/de'
import fr from '@/i18n/locales/fr'
import ru from '@/i18n/locales/ru'

const groups = [
  { id: 1, platform: 'anthropic', name: 'OpenAI display name' },
  { id: 2, platform: 'openai', name: 'Claude display name' },
  { id: 3, platform: 'grok', name: 'Grok' },
  { id: 4, platform: 'kimi', name: 'Kimi' },
  { id: 5, platform: 'deepseek', name: 'DeepSeek' },
  { id: 6, platform: 'composite', name: 'Composite' },
  { id: 7, platform: 'future-platform', name: 'Future' }
]

describe('keyGroupProviders (AC123)', () => {
  it('classifies configured platforms without using display names', () => {
    expect(keyGroupProviders(groups)).toEqual(['anthropic', 'openai', 'other', 'domestic'])
    expect(filterKeyGroupsByProvider(groups, 'anthropic')).toEqual([groups[0]])
    expect(filterKeyGroupsByProvider(groups, 'domestic')).toEqual([groups[3], groups[4]])
    expect(filterKeyGroupsByProvider(groups, 'other')).toEqual([groups[2], groups[5], groups[6]])
    expect(getKeyGroupProvider('minimax')).toBe('domestic')
    expect(getKeyGroupProvider('zhipu')).toBe('domestic')
  })

  it('preserves all original groups and ordering when no provider is selected', () => {
    expect(filterKeyGroupsByProvider(groups, '')).toEqual(groups)
    expect(keyGroupProviders([])).toEqual([])
    expect(filterKeyGroupsByProvider([], 'openai')).toEqual([])
    expect(groups).toHaveLength(7)
  })

  it('clears invalid selections when switching providers but retains valid selections', () => {
    expect(validKeyGroupForProvider(groups, 'openai', 1)).toBeNull()
    expect(validKeyGroupForProvider(groups, 'openai', 2)).toBe(2)
    expect(validKeyGroupForProvider(groups, 'domestic', 4)).toBe(4)
    expect(validKeyGroupForProvider(groups, '', 1)).toBe(1)
    expect(validKeyGroupForProvider(groups, '', 99)).toBeNull()
    expect(validKeyGroupForProvider(groups, 'openai', null)).toBeNull()
  })

  it.each([en, zh, de, fr, ru])('provides translated provider labels and template actions', locale => {
    expect(locale.keys.providerLabel).toBeTruthy()
    expect(locale.keys.allProviders).toBeTruthy()
    for (const provider of keyGroupProviders(groups)) expect(locale.keys.providers[provider]).toBeTruthy()
    expect(locale.keys.useKeyModal.download).toBeTruthy()
    expect(locale.keys.useKeyModal.grok.claudeHint).toContain('ANTHROPIC_MODEL')
  })
})
