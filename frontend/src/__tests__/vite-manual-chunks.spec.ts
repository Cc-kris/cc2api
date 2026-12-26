import { describe, expect, it } from 'vitest'
import { resolveManualChunk } from '../../vite.manual-chunks'

const pnpmPath = (pkg: string, version: string, file: string) =>
  `/repo/frontend/node_modules/.pnpm/${pkg}@${version}/node_modules/${pkg}/${file}`

describe('resolveManualChunk', () => {
  it('keeps payment SDKs out of eager vendor chunks so they load only on demand', () => {
    expect(resolveManualChunk(pnpmPath('@stripe/stripe-js', '9.0.1', 'lib/index.mjs'))).toBeUndefined()
    expect(resolveManualChunk(pnpmPath('@airwallex/components-sdk', '1.30.2', 'lib/index.mjs'))).toBeUndefined()
    expect(resolveManualChunk(pnpmPath('@airwallex/airtracker', '3.2.0', 'lib/index.mjs'))).toBeUndefined()
  })

  it('still groups other third-party packages into their vendor chunks', () => {
    expect(resolveManualChunk(pnpmPath('vue', '3.5.0', 'dist/vue.runtime.mjs'))).toBe('vendor-vue')
    expect(resolveManualChunk(pnpmPath('vue-i18n', '11.0.0', 'dist/vue-i18n.mjs'))).toBe('vendor-i18n')
    expect(resolveManualChunk(pnpmPath('axios', '1.7.0', 'index.js'))).toBe('vendor-misc')
  })

  it('leaves application code to automatic chunking', () => {
    expect(resolveManualChunk('/repo/frontend/src/views/admin/AccountsView.vue')).toBeUndefined()
    expect(resolveManualChunk('/repo/frontend/src/components/payment/StripePaymentInline.vue')).toBeUndefined()
  })
})
