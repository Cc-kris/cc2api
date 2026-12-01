import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { describe, expect, it } from 'vitest'

const source = readFileSync(
  resolve(process.cwd(), 'src/components/account/CreateAccountModal.vue'),
  'utf8'
)

describe('CreateAccountModal Ollama Cloud API-key flow', () => {
  it('switches Ollama Cloud directly to apikey mode and never enters OAuth flow', () => {
    expect(source).toContain("if (form.platform === 'seedace' || form.platform === 'ollama') {\n      form.type = 'apikey'")
    expect(source).toContain("else if (newPlatform === 'seedace' || newPlatform === 'ollama') {\n      accountCategory.value = 'apikey'")
    expect(source).toContain("if (form.platform === 'ollama') {\n    return false\n  }")
    expect(source).toContain("case 'ollama':\n      return 'https://ollama.com'")
  })
})
