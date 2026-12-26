<template>
  <a
    v-if="origin"
    :href="origin"
    :title="origin"
    :aria-label="`${t('admin.accounts.openUpstreamSite')}: ${origin}`"
    target="_blank"
    rel="noopener noreferrer"
    class="inline-flex shrink-0 rounded p-1 text-gray-500 hover:text-primary-600 focus-visible:ring-2 focus-visible:ring-primary-500 dark:text-gray-400 dark:hover:text-primary-400"
    @click.stop
  >
    <svg aria-hidden="true" class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="1.5">
      <path stroke-linecap="round" stroke-linejoin="round" d="M13.5 6H6a2.25 2.25 0 00-2.25 2.25V18A2.25 2.25 0 006 20.25h9.75A2.25 2.25 0 0018 18v-7.5M15 3.75h5.25V9m0-5.25L10.5 13.5" />
    </svg>
  </a>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { sanitizeUrl } from '@/utils/url'
import type { Account } from '@/types'

const props = defineProps<{ account: Account }>()
const { t } = useI18n()
const origin = computed(() => {
  if (props.account.type !== 'apikey' || typeof props.account.credentials?.base_url !== 'string') return ''
  const sanitized = sanitizeUrl(props.account.credentials.base_url)
  if (!sanitized) return ''
  // URL.origin excludes userinfo, paths, query strings and fragments. The shared
  // sanitizer only permits absolute HTTP(S) URLs, so opaque origins cannot pass.
  return new URL(sanitized).origin
})
</script>
