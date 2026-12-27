import type { PublicSettings } from '@/types'

declare global {
  interface Window {
    __APP_CONFIG__?: PublicSettings
    __PUBLIC_SETTINGS__?: PublicSettings
  }
}

export {}
