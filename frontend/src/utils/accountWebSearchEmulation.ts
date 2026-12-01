export type WebSearchEmulationMode = 'default' | 'enabled' | 'disabled'

export function supportsAccountWebSearchEmulation(platform: string | undefined, type: string | undefined): boolean {
  return type === 'apikey' && (platform === 'anthropic' || platform === 'openai')
}

export function readAccountWebSearchEmulation(value: unknown): WebSearchEmulationMode {
  if (value === true || value === 'enabled') return 'enabled'
  return value === 'disabled' ? 'disabled' : 'default'
}

export function writeAccountWebSearchEmulation(extra: Record<string, unknown>, mode: WebSearchEmulationMode): void {
  if (mode === 'default') delete extra.web_search_emulation
  else extra.web_search_emulation = mode
}
