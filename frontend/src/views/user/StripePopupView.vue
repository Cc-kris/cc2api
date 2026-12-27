<template>
  <div class="flex min-h-screen items-center justify-center bg-gray-50 p-4 dark:bg-dark-950">
    <div
      class="w-full max-w-md space-y-4 rounded-xl border border-gray-200 bg-white p-6 shadow-sm dark:border-dark-700 dark:bg-dark-900"
    >
      <!-- Amount + Order ID -->
      <div v-if="amount" class="text-center">
        <p class="text-3xl font-bold" :style="{ color: methodColor }">{{ formattedAmount }}</p>
        <p v-if="orderId" class="mt-1 text-sm text-gray-500 dark:text-dark-400">
          {{ t('payment.orders.orderId') }}: {{ orderId }}
        </p>
      </div>

      <!-- Error -->
      <div v-if="error" class="space-y-3">
        <div
          class="rounded-lg border border-red-200 bg-red-50 p-3 text-sm text-red-600 dark:border-red-700 dark:bg-red-900/30 dark:text-red-400"
        >
          {{ error }}
        </div>
        <button
          class="w-full text-sm underline dark:text-primary-400 dark:hover:text-primary-300"
          :style="{ color: methodColor }"
          @click="closeWindow"
        >
          {{ t('common.close') }}
        </button>
      </div>

      <!-- Success -->
      <div v-else-if="success" class="space-y-3 py-4 text-center">
        <div class="text-5xl text-green-600 dark:text-green-400">✓</div>
        <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('payment.result.success') }}</p>
        <button
          class="text-sm underline dark:text-primary-400 dark:hover:text-primary-300"
          :style="{ color: methodColor }"
          @click="closeWindow"
        >
          {{ t('common.close') }}
        </button>
      </div>

      <!-- Loading / Redirecting -->
      <div v-else class="flex items-center justify-center py-8">
        <div
          class="h-8 w-8 animate-spin rounded-full border-2 border-t-transparent"
          :style="{ borderColor: methodColor, borderTopColor: 'transparent' }"
        />
        <span class="ml-3 text-sm text-gray-500 dark:text-dark-400">{{ hint }}</span>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, onMounted, onUnmounted } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { extractI18nErrorMessage } from '@/utils/apiError'
import { isMobileDevice } from '@/utils/device'
import { formatPaymentAmount, normalizePaymentCurrency } from '@/components/payment/currency'

interface StripeWithWechatPay {
  confirmWechatPayPayment(clientSecret: string, options: Record<string, unknown>): Promise<{ error?: { message?: string }; paymentIntent?: { status: string } }>
}

const METHOD_COLORS: Record<string, string> = {
  alipay: '#00AEEF',
  wechat_pay: '#07C160',
}
const DEFAULT_METHOD_COLOR = '#635bff'

const i18n = useI18n()
const { t } = i18n
const route = useRoute()

const orderId = String(route.query.order_id || '')
const method = String(route.query.method || 'alipay')
const amount = String(route.query.amount || '')
const currency = normalizePaymentCurrency(String(route.query.currency || ''))

const methodColor = computed(() => METHOD_COLORS[method] || DEFAULT_METHOD_COLOR)

const localeCode = computed(() => {
  const raw = i18n.locale as unknown
  if (typeof raw === 'string') return raw
  if (raw && typeof raw === 'object' && 'value' in raw) {
    return String((raw as { value?: string }).value || '')
  }
  return undefined
})

const formattedAmount = computed(() => {
  const num = Number(amount)
  if (!Number.isFinite(num)) return amount
  return formatPaymentAmount(num, currency, localeCode.value)
})

const error = ref('')
const success = ref(false)
const hint = ref(t('payment.stripePopup.redirecting'))

let pollTimer: ReturnType<typeof setInterval> | null = null
let initTimeoutTimer: ReturnType<typeof setTimeout> | null = null
let closeTimer: ReturnType<typeof setTimeout> | null = null
let messageHandler: ((event: MessageEvent) => void) | null = null
let pollInFlight = false
let disposed = false

function closeWindow() { window.close() }

function clearInitTimeout() {
  if (initTimeoutTimer !== null) {
    clearTimeout(initTimeoutTimer)
    initTimeoutTimer = null
  }
}

function clearMessageHandler() {
  if (messageHandler) {
    window.removeEventListener('message', messageHandler)
    messageHandler = null
  }
}

function cleanup() {
  clearInitTimeout()
  clearMessageHandler()
  if (pollTimer !== null) { clearInterval(pollTimer); pollTimer = null }
  if (closeTimer !== null) { clearTimeout(closeTimer); closeTimer = null }
}

function scheduleClose() {
  if (disposed) return
  if (closeTimer !== null) clearTimeout(closeTimer)
  closeTimer = setTimeout(() => {
    if (!disposed) closeWindow()
  }, 2000)
}

function readAuthToken(): string {
  const stored = localStorage.getItem('auth_token')
  if (stored) return stored
  const cookieToken = document.cookie
    .split('; ')
    .find(c => c.startsWith('auth_token='))
    ?.split('=')[1]
  return cookieToken || ''
}

onMounted(() => {
  messageHandler = (event: MessageEvent) => {
    if (event.origin !== window.location.origin) return
    if (event.data?.type !== 'STRIPE_POPUP_INIT') return
    clearInitTimeout()
    clearMessageHandler()
    initStripe(event.data.clientSecret, event.data.publishableKey)
  }
  window.addEventListener('message', messageHandler)

  if (window.opener) {
    window.opener.postMessage({ type: 'STRIPE_POPUP_READY' }, window.location.origin)
  }

  initTimeoutTimer = setTimeout(() => {
    initTimeoutTimer = null
    if (!disposed && !error.value && !success.value) {
      clearMessageHandler()
      error.value = t('payment.stripePopup.timeout')
    }
  }, 15000)
})

onUnmounted(() => {
  disposed = true
  cleanup()
})

async function initStripe(clientSecret: string, publishableKey: string) {
  if (disposed) return
  if (!clientSecret || !publishableKey) {
    error.value = t('payment.stripeMissingParams')
    return
  }
  try {
    const { loadStripe } = await import('@stripe/stripe-js')
    if (disposed) return
    const stripe = await loadStripe(publishableKey)
    if (disposed) return
    if (!stripe) { error.value = t('payment.stripeLoadFailed'); return }

    const returnUrl = window.location.origin + '/payment/result?order_id=' + orderId + '&status=success'

    if (method === 'alipay') {
      // Alipay: redirect this popup to Alipay payment page
      const { error: err } = await stripe.confirmAlipayPayment(clientSecret, { return_url: returnUrl })
      if (!disposed && err) error.value = err.message || t('payment.result.failed')
    } else if (method === 'wechat_pay') {
      // WeChat: Stripe shows its built-in QR dialog, user scans, promise resolves
      hint.value = t('payment.stripePopup.loadingQr')
      const result = await (stripe as unknown as StripeWithWechatPay).confirmWechatPayPayment(clientSecret, {
        payment_method_options: { wechat_pay: { client: isMobileDevice() ? 'mobile_web' : 'web' } },
      })
      if (disposed) return
      if (result.error) {
        error.value = result.error.message || t('payment.result.failed')
      } else if (result.paymentIntent?.status === 'succeeded') {
        success.value = true
        scheduleClose()
      } else {
        // Payment not completed (user closed QR dialog)
        startPolling()
      }
    }
  } catch (err: unknown) {
    if (!disposed) {
      error.value = extractI18nErrorMessage(err, t, 'payment.errors', t('payment.stripeLoadFailed'))
    }
  }
}

function startPolling() {
  if (disposed || pollTimer !== null) return
  pollTimer = setInterval(async () => {
    if (disposed || pollInFlight || success.value) return
    pollInFlight = true
    try {
      const token = readAuthToken()
      const res = await fetch('/api/v1/payment/orders/' + orderId, {
        headers: token ? { Authorization: 'Bearer ' + token } : {},
        credentials: 'include',
      })
      if (disposed || !res.ok) return
      const data = await res.json()
      if (disposed) return
      const status = data?.data?.status
      if (status === 'COMPLETED' || status === 'PAID') {
        if (pollTimer !== null) { clearInterval(pollTimer); pollTimer = null }
        success.value = true
        scheduleClose()
      }
    } catch { /* ignore */ } finally {
      pollInFlight = false
    }
  }, 3000)
}
</script>
