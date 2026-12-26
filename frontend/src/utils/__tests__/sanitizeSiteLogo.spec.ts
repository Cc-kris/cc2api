import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import { DEFAULT_SITE_LOGO, sanitizeSiteLogo } from '../sanitizeSiteLogo'

const srcRoot = resolve(dirname(fileURLToPath(import.meta.url)), '../..')

describe('sanitizeSiteLogo', () => {
  it('allows http(s), single-slash relative paths, and safe image data URLs', () => {
    expect(sanitizeSiteLogo('https://example.com/logo.png')).toBe('https://example.com/logo.png')
    expect(sanitizeSiteLogo('http://example.com/logo.svg')).toBe('http://example.com/logo.svg')
    expect(sanitizeSiteLogo('/uploads/custom-logo.svg')).toBe('/uploads/custom-logo.svg')

    const pngData = 'data:image/png;base64,iVBORw0KGgo='
    expect(sanitizeSiteLogo(pngData)).toBe(pngData)

    const svgUtf8 = 'data:image/svg+xml;utf8,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%3E%3Ccircle%20r%3D%2210%22%2F%3E%3C%2Fsvg%3E'
    expect(sanitizeSiteLogo(svgUtf8)).toBe(svgUtf8)

    const svgBase64 = `data:image/svg+xml;base64,${btoa('<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>')}`
    expect(sanitizeSiteLogo(svgBase64)).toBe(svgBase64)
  })

  it('rejects javascript:, protocol-relative URLs, raw markup, and unsafe SVG data URLs', () => {
    expect(sanitizeSiteLogo('')).toBe(DEFAULT_SITE_LOGO)
    expect(sanitizeSiteLogo(null)).toBe(DEFAULT_SITE_LOGO)
    expect(sanitizeSiteLogo('javascript:alert(1)')).toBe(DEFAULT_SITE_LOGO)
    expect(sanitizeSiteLogo('vbscript:msgbox(1)')).toBe(DEFAULT_SITE_LOGO)
    expect(sanitizeSiteLogo('//evil.example/logo.png')).toBe(DEFAULT_SITE_LOGO)
    expect(sanitizeSiteLogo('data:text/html,<script>alert(1)</script>')).toBe(DEFAULT_SITE_LOGO)
    expect(sanitizeSiteLogo('<svg onload="alert(1)"></svg>')).toBe(DEFAULT_SITE_LOGO)

    const xssSvgUtf8 = 'data:image/svg+xml;utf8,' + encodeURIComponent('<svg><script>alert(1)</script></svg>')
    expect(sanitizeSiteLogo(xssSvgUtf8)).toBe(DEFAULT_SITE_LOGO)

    const xssSvgBase64 = `data:image/svg+xml;base64,${btoa('<svg onload="alert(1)"></svg>')}`
    expect(sanitizeSiteLogo(xssSvgBase64)).toBe(DEFAULT_SITE_LOGO)
  })

  it('is wired into AppSidebar, AuthLayout, HomeView, and KeyUsageView with object-contain rendering', () => {
    const files = [
      'components/layout/AppSidebar.vue',
      'components/layout/AuthLayout.vue',
      'views/HomeView.vue',
      'views/KeyUsageView.vue',
    ]

    for (const rel of files) {
      const source = readFileSync(resolve(srcRoot, rel), 'utf8')
      expect(source, rel).toContain("import { sanitizeSiteLogo } from '@/utils/sanitizeSiteLogo'")
      expect(source, rel).toContain('sanitizeSiteLogo(')
      expect(source, rel).toContain('object-contain')
      expect(source, rel).toContain('items-center justify-center')
    }
  })
})
