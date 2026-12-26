/**
 * Rollup manualChunks 分包规则（被 vite.config.ts 引用，便于单元测试）。
 *
 * 支付 SDK（Stripe、Airwallex）在模块求值时就会注入第三方脚本或 modulepreload：
 * - @stripe/stripe-js 在导入后的微任务里注入 https://js.stripe.com
 * - @airwallex/components-sdk 顶层调用 prefetchScripts，注入 static/checkout.airwallex.com
 *
 * 这些包只能由支付页面通过动态 import() 按需加载。若被归入 vendor-misc 这类
 * 被入口静态引用的分包，它们的副作用会在所有页面（例如 /admin/accounts）启动时执行。
 * 因此这些包不交给手动分包，由 Rollup 自动分块，只在动态 import 时才加载。
 */
const ON_DEMAND_PAYMENT_SDK_PACKAGES = ['/@stripe/', '/@airwallex/']

export function resolveManualChunk(id: string): string | undefined {
  if (!id.includes('node_modules')) {
    // 应用代码：按入口点自动分包，不手动干预，避免循环依赖
    return undefined
  }

  if (ON_DEMAND_PAYMENT_SDK_PACKAGES.some((pkg) => id.includes(pkg))) {
    return undefined
  }

  // Vue 核心库
  if (
    id.includes('/vue/') ||
    id.includes('/vue-router/') ||
    id.includes('/pinia/') ||
    id.includes('/@vue/')
  ) {
    return 'vendor-vue'
  }

  // UI 工具库（较大，单独分离）
  if (id.includes('/@vueuse/') || id.includes('/xlsx/')) {
    return 'vendor-ui'
  }

  // 图表库
  if (id.includes('/chart.js/') || id.includes('/vue-chartjs/')) {
    return 'vendor-chart'
  }

  // 国际化
  if (id.includes('/vue-i18n/') || id.includes('/@intlify/')) {
    return 'vendor-i18n'
  }

  // 其他小型第三方库合并
  return 'vendor-misc'
}
