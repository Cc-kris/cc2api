import { describe, expect, it } from 'vitest'
import en from '../locales/en'
import zh from '../locales/zh'

describe('account page copy (V09-R44)', () => {
  it.each([['en', en], ['zh', zh]] as const)('has the expired status key and the corrected warnings in %s', (_locale, messages) => {
    expect(messages.admin.accounts.status.expired.trim().length).toBeGreaterThan(0)
    expect(messages.admin.accounts.customErrorCodesWarning).toMatch(/500/)
    expect(messages.admin.channels.modelConflict).toMatch(/\{model1\}.*\{model2\}/)
    expect(messages.admin.accounts.dataImportInvalidFile.trim().length).toBeGreaterThan(0)
    expect(messages.admin.accounts.dataImportFileTooLarge).toContain('{max}')
  })

  it('explains that custom error codes do not force a 500 response', () => {
    expect(en.admin.accounts.customErrorCodesWarning).not.toMatch(/Other errors will return 500/)
    expect(zh.admin.accounts.customErrorCodesWarning).not.toMatch(/其他错误将返回 500/)
  })
})
