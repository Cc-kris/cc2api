<template>
  <BaseDialog
    :show="show"
    :title="t('admin.accounts.reAuthorizeAccount')"
    width="normal"
    @close="handleClose"
  >
    <div v-if="account" class="space-y-4">
      <!-- Account Info -->
      <div
        class="rounded-lg border border-gray-200 bg-gray-50 p-4 dark:border-dark-600 dark:bg-dark-700"
      >
        <div class="flex items-center gap-3">
          <div
            :class="[
              'flex h-10 w-10 items-center justify-center rounded-lg bg-gradient-to-br',
              isGrok
                ? 'from-zinc-500 to-zinc-700'
                : isOpenAILike
                  ? 'from-green-500 to-green-600'
                  : isGemini
                    ? 'from-blue-500 to-blue-600'
                    : isAntigravity
                      ? 'from-purple-500 to-purple-600'
                      : 'from-orange-500 to-orange-600'
            ]"
          >
            <Icon name="sparkles" size="md" class="text-white" />
          </div>
          <div>
            <span class="block font-semibold text-gray-900 dark:text-white">{{
              account.name
            }}</span>
            <span class="text-sm text-gray-500 dark:text-gray-400">
              {{
                isGrok
                  ? t('admin.accounts.oauth.grok.accountLabel')
                  : isOpenAI
                    ? t('admin.accounts.openaiAccount')
                    : isGemini
                      ? t('admin.accounts.geminiAccount')
                      : isAntigravity
                        ? t('admin.accounts.antigravityAccount')
                        : t('admin.accounts.claudeCodeAccount')
              }}
            </span>
          </div>
        </div>
      </div>

      <!-- Add Method Display (Claude only, locked to current account type) -->
      <div
        v-if="isAnthropic && lockedAnthropicAuthMethod"
        data-testid="anthropic-auth-method-locked"
        class="rounded-lg border border-gray-200 bg-gray-50 p-4 dark:border-dark-600 dark:bg-dark-700"
      >
        <div class="mb-2 text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.accounts.oauth.authMethod') }}
        </div>
        <div class="flex items-center gap-3">
          <span class="text-sm font-medium text-gray-900 dark:text-white">
            {{
              lockedAnthropicAuthMethod === 'oauth'
                ? t('admin.accounts.types.oauth')
                : t('admin.accounts.setupTokenLongLived')
            }}
          </span>
        </div>
      </div>

      <!-- Gemini OAuth Type Display (read-only) -->
      <div v-if="isGemini" class="rounded-lg border border-gray-200 bg-gray-50 p-4 dark:border-dark-600 dark:bg-dark-700">
        <div class="mb-2 text-sm font-medium text-gray-700 dark:text-gray-300">
          {{ t('admin.accounts.oauth.gemini.oauthTypeLabel') }}
        </div>
        <div class="flex items-center gap-3">
          <div
            :class="[
              'flex h-8 w-8 shrink-0 items-center justify-center rounded-lg',
              geminiOAuthType === 'google_one'
                ? 'bg-purple-500 text-white'
                : geminiOAuthType === 'code_assist'
                  ? 'bg-blue-500 text-white'
                  : 'bg-amber-500 text-white'
            ]"
          >
            <Icon v-if="geminiOAuthType === 'google_one'" name="user" size="sm" />
            <Icon v-else-if="geminiOAuthType === 'code_assist'" name="cloud" size="sm" />
            <Icon v-else name="sparkles" size="sm" />
          </div>
          <div>
            <span class="block text-sm font-medium text-gray-900 dark:text-white">
              {{
                geminiOAuthType === 'google_one'
                  ? 'Google One'
                  : geminiOAuthType === 'code_assist'
                    ? t('admin.accounts.gemini.oauthType.builtInTitle')
                    : t('admin.accounts.gemini.oauthType.customTitle')
              }}
            </span>
            <span class="text-xs text-gray-500 dark:text-gray-400">
              {{
                geminiOAuthType === 'google_one'
                  ? '个人账号'
                  : geminiOAuthType === 'code_assist'
                    ? t('admin.accounts.gemini.oauthType.builtInDesc')
                    : t('admin.accounts.gemini.oauthType.customDesc')
              }}
            </span>
          </div>
        </div>
      </div>

      <OAuthAuthorizationFlow
        ref="oauthFlowRef"
        :add-method="addMethod"
        :auth-url="currentAuthUrl"
        :session-id="currentSessionId"
        :loading="currentLoading"
        :error="currentError"
        :show-help="isAnthropic"
        :show-proxy-warning="isAnthropic"
        :show-cookie-option="isAnthropic"
        :show-refresh-token-option="isOpenAIUserOAuth"
        :refresh-token-desc="isOpenAIUserOAuth ? t('admin.accounts.oauth.openai.reauthRefreshTokenDesc') : undefined"
        :refresh-token-action-label="isOpenAIUserOAuth ? t('admin.accounts.oauth.openai.validateAndReauth') : undefined"
        :allow-multiple="false"
        :method-label="t('admin.accounts.inputMethod')"
        :platform="isGrok ? 'grok' : isOpenAI ? 'openai' : isGemini ? 'gemini' : isAntigravity ? 'antigravity' : 'anthropic'"
        :show-project-id="isGemini && geminiOAuthType === 'code_assist'"
        @generate-url="handleGenerateUrl"
        @cookie-auth="handleCookieAuth"
        @validate-refresh-token="handleValidateRefreshToken"
      />

    </div>

    <template #footer>
      <div v-if="account" class="flex justify-between gap-3">
        <button type="button" class="btn btn-secondary" @click="handleClose">
          {{ t('common.cancel') }}
        </button>
        <button
          v-if="isManualInputMethod"
          type="button"
          :disabled="!canExchangeCode"
          class="btn btn-primary"
          @click="handleExchangeCode"
        >
          <svg
            v-if="currentLoading"
            class="-ml-1 mr-2 h-4 w-4 animate-spin"
            fill="none"
            viewBox="0 0 24 24"
          >
            <circle
              class="opacity-25"
              cx="12"
              cy="12"
              r="10"
              stroke="currentColor"
              stroke-width="4"
            ></circle>
            <path
              class="opacity-75"
              fill="currentColor"
              d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"
            ></path>
          </svg>
          {{
            currentLoading
              ? t('admin.accounts.oauth.verifying')
              : t('admin.accounts.oauth.completeAuth')
          }}
        </button>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref, computed, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { adminAPI } from '@/api/admin'
import {
  useAccountOAuth,
  type AddMethod,
  type AuthInputMethod
} from '@/composables/useAccountOAuth'
import { useOpenAIOAuth } from '@/composables/useOpenAIOAuth'
import { useGrokOAuth } from '@/composables/useGrokOAuth'
import { useGeminiOAuth } from '@/composables/useGeminiOAuth'
import { useAntigravityOAuth } from '@/composables/useAntigravityOAuth'
import { isOpenAIUserOAuthAccount } from '@/components/account/credentialsBuilder'
import { extractI18nErrorMessage } from '@/utils/apiError'
import type { Account } from '@/types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import OAuthAuthorizationFlow from '@/components/account/OAuthAuthorizationFlow.vue'

// Type for exposed OAuthAuthorizationFlow component
// Note: defineExpose automatically unwraps refs, so we use the unwrapped types
interface OAuthFlowExposed {
  authCode: string
  oauthState: string
  projectId: string
  sessionKey: string
  inputMethod: AuthInputMethod
  reset: () => void
}

interface Props {
  show: boolean
  account: Account | null
}

const props = defineProps<Props>()
const emit = defineEmits<{
  close: []
  reauthorized: [account: Account]
}>()

const appStore = useAppStore()
const { t } = useI18n()

// OAuth composables
const claudeOAuth = useAccountOAuth()
const openaiOAuth = useOpenAIOAuth()
const geminiOAuth = useGeminiOAuth()
const antigravityOAuth = useAntigravityOAuth()
const grokOAuth = useGrokOAuth()
const grokSaving = ref(false)
const applyingCredentials = ref(false)

// Refs
const oauthFlowRef = ref<OAuthFlowExposed | null>(null)

// State
const geminiOAuthType = ref<'code_assist' | 'google_one' | 'ai_studio'>('code_assist')

// Computed - check platform
const isGrok = computed(() => props.account?.platform === 'grok')
const isOpenAI = computed(() => props.account?.platform === 'openai')
const isOpenAIUserOAuth = computed(() => isOpenAIUserOAuthAccount(props.account))
const isOpenAILike = computed(() => isOpenAI.value)
const isGemini = computed(() => props.account?.platform === 'gemini')
const isAnthropic = computed(() => props.account?.platform === 'anthropic')
const isAntigravity = computed(() => props.account?.platform === 'antigravity')

// Strictly lock Anthropic re-auth method to the account's current type so
// credentials exchanged via one flow are never written back to another type.
const lockedAnthropicAuthMethod = computed<AddMethod | null>(() => {
  if (!isAnthropic.value || !props.account) return null
  if (props.account.type === 'oauth' || props.account.type === 'setup-token') {
    return props.account.type
  }
  return null
})
const addMethod = computed<AddMethod>(() => lockedAnthropicAuthMethod.value ?? 'oauth')

// Computed - current OAuth state based on platform
const currentOAuth = computed(() => {
  if (isGrok.value) return grokOAuth
  if (isOpenAILike.value) return openaiOAuth
  if (isGemini.value) return geminiOAuth
  if (isAntigravity.value) return antigravityOAuth
  return claudeOAuth
})
const currentAuthUrl = computed(() => currentOAuth.value.authUrl.value)
const currentSessionId = computed(() => currentOAuth.value.sessionId.value)
const currentLoading = computed(
  () => currentOAuth.value.loading.value || applyingCredentials.value || (isGrok.value && grokSaving.value)
)
const currentError = computed(() => currentOAuth.value.error.value)

// Computed
const isManualInputMethod = computed(() => {
  if (isOpenAIUserOAuth.value && oauthFlowRef.value?.inputMethod === 'refresh_token') {
    return false
  }
  // OpenAI/Gemini/Antigravity always use manual input (no cookie auth option)
  return isGrok.value || isOpenAILike.value || isGemini.value || isAntigravity.value || oauthFlowRef.value?.inputMethod === 'manual'
})

const canExchangeCode = computed(() => {
  const authCode = oauthFlowRef.value?.authCode || ''
  const sessionId = currentSessionId.value
  const loading = currentLoading.value
  return authCode.trim() && sessionId && !loading
})

// Watchers
watch(
  () => props.show,
  (newVal) => {
    if (newVal && props.account) {
      if (isGemini.value) {
        const creds = (props.account.credentials || {}) as Record<string, unknown>
        geminiOAuthType.value =
          creds.oauth_type === 'google_one'
            ? 'google_one'
            : creds.oauth_type === 'ai_studio'
              ? 'ai_studio'
              : 'code_assist'
      }
    } else {
      resetState()
    }
  }
)

// Methods
const resetState = () => {
  geminiOAuthType.value = 'code_assist'
  applyingCredentials.value = false
  claudeOAuth.resetState()
  openaiOAuth.resetState()
  geminiOAuth.resetState()
  antigravityOAuth.resetState()
  grokOAuth.resetState()
  oauthFlowRef.value?.reset()
}

const handleClose = () => {
  emit('close')
}

const handleGenerateUrl = async () => {
  if (!props.account) return

  if (isGrok.value) {
    await grokOAuth.generateAuthUrl(props.account.proxy_id)
  } else if (isOpenAILike.value) {
    await openaiOAuth.generateAuthUrl(props.account.proxy_id)
  } else if (isGemini.value) {
    const creds = (props.account.credentials || {}) as Record<string, unknown>
    const tierId = typeof creds.tier_id === 'string' ? creds.tier_id : undefined
    const projectId = geminiOAuthType.value === 'code_assist' ? oauthFlowRef.value?.projectId : undefined
    await geminiOAuth.generateAuthUrl(props.account.proxy_id, projectId, geminiOAuthType.value, tierId)
  } else if (isAntigravity.value) {
    await antigravityOAuth.generateAuthUrl(props.account.proxy_id)
  } else {
    const authMethod = lockedAnthropicAuthMethod.value
    if (!authMethod) {
      claudeOAuth.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')
      appStore.showError(claudeOAuth.error.value)
      return
    }
    await claudeOAuth.generateAuthUrl(authMethod, props.account.proxy_id)
  }
}

const hasNonEmptyAccessToken = (tokenInfo: Record<string, unknown> | null | undefined): boolean => {
  return typeof tokenInfo?.access_token === 'string' && tokenInfo.access_token.trim().length > 0
}

const formatApplyOAuthError = (error: unknown, fallbackKey = 'admin.accounts.oauth.authFailed'): string => {
  return extractI18nErrorMessage(error, t, 'admin.accounts.oauth.applyErrors', t(fallbackKey))
}

const applyCredentialsWithGuard = async (
  account: Account,
  errorRef: { value: string },
  credentials: Record<string, unknown>,
  extra?: Record<string, unknown>,
  fallbackKey = 'admin.accounts.oauth.authFailed'
): Promise<boolean> => {
  applyingCredentials.value = true
  try {
    const updatedAccount = await adminAPI.accounts.applyOAuthCredentials(account.id, {
      credentials,
      ...(extra ? { extra } : {})
    })
    if (!props.show || props.account?.id !== account.id) return false
    appStore.showSuccess(t('admin.accounts.reAuthorizedSuccess'))
    emit('reauthorized', updatedAccount)
    handleClose()
    return true
  } catch (error: unknown) {
    const message = formatApplyOAuthError(error, fallbackKey)
    errorRef.value = message
    appStore.showError(message)
    return false
  } finally {
    applyingCredentials.value = false
  }
}

const handleValidateRefreshToken = async (refreshToken: string) => {
  if (!props.account || !isOpenAIUserOAuth.value || currentLoading.value) return
  const trimmed = refreshToken.trim()
  if (!trimmed) return

  const account = props.account
  const rawClientId = account.credentials?.client_id
  const clientId = typeof rawClientId === 'string' && rawClientId.trim() ? rawClientId.trim() : undefined

  const tokenInfo = await openaiOAuth.validateRefreshToken(trimmed, account.proxy_id, clientId)
  if (!tokenInfo || !props.show || props.account?.id !== account.id) return
  if (!hasNonEmptyAccessToken(tokenInfo)) {
    openaiOAuth.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_ACCESS_TOKEN_REQUIRED')
    appStore.showError(openaiOAuth.error.value)
    return
  }

  const credentials = openaiOAuth.buildCredentials(tokenInfo)
  const extra = openaiOAuth.buildExtraInfo(tokenInfo)
  await applyCredentialsWithGuard(account, openaiOAuth.error, credentials, extra)
}

const handleExchangeCode = async () => {
  if (!props.account) return

  const authCode = oauthFlowRef.value?.authCode || ''
  if (!authCode.trim()) return

  if (isGrok.value) {
    const account = props.account
    const sessionId = grokOAuth.sessionId.value
    const state = grokOAuth.state.value
    if (!sessionId || !state || currentLoading.value) return
    grokSaving.value = true
    try {
      const tokenInfo = await grokOAuth.exchangeAuthCode({ code: authCode, sessionId, state, proxyId: account.proxy_id })
      if (!tokenInfo || !props.show || props.account?.id !== account.id || grokOAuth.sessionId.value !== sessionId) return
      // A reauthorization changes tokens, not the account's forwarding configuration.
      const updated = await adminAPI.accounts.update(account.id, {
        type: 'oauth',
        credentials: {
          ...account.credentials,
          refresh_token: '',
          id_token: '',
          ...grokOAuth.buildCredentials(tokenInfo)
        },
        extra: { ...account.extra, ...grokOAuth.buildExtraInfo(tokenInfo) }
      })
      const result = updated.status === 'error' ? await adminAPI.accounts.clearError(account.id) : updated
      appStore.showSuccess(t('admin.accounts.reAuthorizedSuccess'))
      emit('reauthorized', result)
      handleClose()
    } catch {
      grokOAuth.error.value = t('admin.accounts.oauth.authFailed')
      appStore.showError(grokOAuth.error.value)
    } finally {
      grokSaving.value = false
    }
  } else if (isOpenAILike.value) {
    if (!isOpenAIUserOAuth.value) {
      openaiOAuth.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')
      appStore.showError(openaiOAuth.error.value)
      return
    }
    // OpenAI User OAuth flow
    const account = props.account
    const oauthClient = openaiOAuth
    const sessionId = oauthClient.sessionId.value
    if (!sessionId) return
    const stateToUse = (oauthFlowRef.value?.oauthState || oauthClient.oauthState.value || '').trim()
    if (!stateToUse) {
      oauthClient.error.value = t('admin.accounts.oauth.authFailed')
      appStore.showError(oauthClient.error.value)
      return
    }

    const tokenInfo = await oauthClient.exchangeAuthCode(
      authCode.trim(),
      sessionId,
      stateToUse,
      account.proxy_id
    )
    if (!tokenInfo || !props.show || props.account?.id !== account.id) return
    if (!hasNonEmptyAccessToken(tokenInfo)) {
      oauthClient.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_ACCESS_TOKEN_REQUIRED')
      appStore.showError(oauthClient.error.value)
      return
    }

    // Build credentials and extra info
    const credentials = oauthClient.buildCredentials(tokenInfo)
    const extra = oauthClient.buildExtraInfo(tokenInfo)

    await applyCredentialsWithGuard(account, oauthClient.error, credentials, extra)
  } else if (isGemini.value) {
    const sessionId = geminiOAuth.sessionId.value
    if (!sessionId) return

    const stateFromInput = oauthFlowRef.value?.oauthState || ''
    const stateToUse = stateFromInput || geminiOAuth.state.value
    if (!stateToUse) return

    const tokenInfo = await geminiOAuth.exchangeAuthCode({
      code: authCode.trim(),
      sessionId,
      state: stateToUse,
      proxyId: props.account.proxy_id,
      oauthType: geminiOAuthType.value,
      tierId: typeof (props.account.credentials as any)?.tier_id === 'string' ? ((props.account.credentials as any).tier_id as string) : undefined
    })
    if (!tokenInfo) return

    const credentials = geminiOAuth.buildCredentials(tokenInfo)

    try {
      await adminAPI.accounts.update(props.account.id, {
        type: 'oauth',
        credentials
      })
      const updatedAccount = await adminAPI.accounts.clearError(props.account.id)
      appStore.showSuccess(t('admin.accounts.reAuthorizedSuccess'))
      emit('reauthorized', updatedAccount)
      handleClose()
    } catch (error: any) {
      geminiOAuth.error.value = error.response?.data?.detail || t('admin.accounts.oauth.authFailed')
      appStore.showError(geminiOAuth.error.value)
    }
  } else if (isAntigravity.value) {
    // Antigravity OAuth flow
    const sessionId = antigravityOAuth.sessionId.value
    if (!sessionId) return

    const stateFromInput = oauthFlowRef.value?.oauthState || ''
    const stateToUse = stateFromInput || antigravityOAuth.state.value
    if (!stateToUse) return

    const tokenInfo = await antigravityOAuth.exchangeAuthCode({
      code: authCode.trim(),
      sessionId,
      state: stateToUse,
      proxyId: props.account.proxy_id
    })
    if (!tokenInfo) return

    const credentials = antigravityOAuth.buildCredentials(tokenInfo)

    try {
      await adminAPI.accounts.update(props.account.id, {
        type: 'oauth',
        credentials
      })
      const updatedAccount = await adminAPI.accounts.clearError(props.account.id)
      appStore.showSuccess(t('admin.accounts.reAuthorizedSuccess'))
      emit('reauthorized', updatedAccount)
      handleClose()
    } catch (error: any) {
      antigravityOAuth.error.value = error.response?.data?.detail || t('admin.accounts.oauth.authFailed')
      appStore.showError(antigravityOAuth.error.value)
    }
  } else {
    // Claude OAuth / setup-token flow (locked to current account type)
    const account = props.account
    const authMethod = lockedAnthropicAuthMethod.value
    if (!authMethod) {
      claudeOAuth.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')
      appStore.showError(claudeOAuth.error.value)
      return
    }
    const sessionId = claudeOAuth.sessionId.value
    if (!sessionId) return

    claudeOAuth.loading.value = true
    claudeOAuth.error.value = ''

    try {
      const proxyConfig = account.proxy_id ? { proxy_id: account.proxy_id } : {}
      const endpoint =
        authMethod === 'oauth'
          ? '/admin/accounts/exchange-code'
          : '/admin/accounts/exchange-setup-token-code'

      const tokenInfo = await adminAPI.accounts.exchangeCode(endpoint, {
        session_id: sessionId,
        code: authCode.trim(),
        ...proxyConfig
      })
      if (!props.show || props.account?.id !== account.id) return
      if (!hasNonEmptyAccessToken(tokenInfo)) {
        claudeOAuth.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_ACCESS_TOKEN_REQUIRED')
        appStore.showError(claudeOAuth.error.value)
        return
      }

      const extra = claudeOAuth.buildExtraInfo(tokenInfo)

      const updatedAccount = await adminAPI.accounts.applyOAuthCredentials(account.id, {
        credentials: tokenInfo,
        ...(extra ? { extra } : {})
      })
      if (!props.show || props.account?.id !== account.id) return

      appStore.showSuccess(t('admin.accounts.reAuthorizedSuccess'))
      emit('reauthorized', updatedAccount)
      handleClose()
    } catch (error: unknown) {
      claudeOAuth.error.value = formatApplyOAuthError(error)
      appStore.showError(claudeOAuth.error.value)
    } finally {
      claudeOAuth.loading.value = false
    }
  }
}

const handleCookieAuth = async (sessionKey: string) => {
  if (!props.account || !isAnthropic.value) return

  const authMethod = lockedAnthropicAuthMethod.value
  if (!authMethod) {
    claudeOAuth.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_APPLY_NOT_ALLOWED')
    appStore.showError(claudeOAuth.error.value)
    return
  }

  const account = props.account
  claudeOAuth.loading.value = true
  claudeOAuth.error.value = ''

  try {
    const proxyConfig = account.proxy_id ? { proxy_id: account.proxy_id } : {}
    const endpoint =
      authMethod === 'oauth'
        ? '/admin/accounts/cookie-auth'
        : '/admin/accounts/setup-token-cookie-auth'

    const tokenInfo = await adminAPI.accounts.exchangeCode(endpoint, {
      session_id: '',
      code: sessionKey.trim(),
      ...proxyConfig
    })
    if (!props.show || props.account?.id !== account.id) return
    if (!hasNonEmptyAccessToken(tokenInfo)) {
      claudeOAuth.error.value = t('admin.accounts.oauth.applyErrors.OAUTH_ACCESS_TOKEN_REQUIRED')
      appStore.showError(claudeOAuth.error.value)
      return
    }

    const extra = claudeOAuth.buildExtraInfo(tokenInfo)

    const updatedAccount = await adminAPI.accounts.applyOAuthCredentials(account.id, {
      credentials: tokenInfo,
      ...(extra ? { extra } : {})
    })
    if (!props.show || props.account?.id !== account.id) return

    appStore.showSuccess(t('admin.accounts.reAuthorizedSuccess'))
    emit('reauthorized', updatedAccount)
    handleClose()
  } catch (error: unknown) {
    claudeOAuth.error.value = formatApplyOAuthError(error, 'admin.accounts.oauth.cookieAuthFailed')
    appStore.showError(claudeOAuth.error.value)
  } finally {
    claudeOAuth.loading.value = false
  }
}
</script>
