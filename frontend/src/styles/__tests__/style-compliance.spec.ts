import { describe, expect, it } from 'vitest'
import fs from 'node:fs'
import path from 'node:path'

const SRC_ROOT = path.resolve(__dirname, '../..')

function collectSourceFiles(dir: string, acc: string[] = []): string[] {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name)
    if (entry.isDirectory()) {
      if (entry.name === '__tests__' || entry.name === 'node_modules') continue
      collectSourceFiles(full, acc)
    } else if (/\.(vue|ts|tsx|js|css|scss)$/.test(entry.name)) {
      acc.push(full)
    }
  }
  return acc
}

describe('V10-T23 style compliance gate', () => {
  const files = collectSourceFiles(SRC_ROOT)

  it('forbids foreign --neolab-* CSS variables across frontend/src', () => {
    const violations: string[] = []
    for (const file of files) {
      const content = fs.readFileSync(file, 'utf8')
      if (/--neolab-/.test(content)) {
        violations.push(path.relative(SRC_ROOT, file))
      }
    }
    expect(violations).toEqual([])
  })

  it('forbids bi-layout-overrides.css and public-dark-ink.css references', () => {
    const violations: string[] = []
    for (const file of files) {
      const content = fs.readFileSync(file, 'utf8')
      if (/bi-layout-overrides\.css|public-dark-ink\.css/.test(content)) {
        violations.push(path.relative(SRC_ROOT, file))
      }
    }
    expect(violations).toEqual([])
  })
})
