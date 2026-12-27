<script setup lang="ts">
import { RouterView, useRouter, useRoute } from 'vue-router'
import { onMounted, onBeforeUnmount, watch } from 'vue'
import Toast from '@/components/common/Toast.vue'
import NavigationProgress from '@/components/common/NavigationProgress.vue'
import { resolveRouteDocumentTitle } from '@/router/title'
import AnnouncementPopup from '@/components/common/AnnouncementPopup.vue'
import { useAppStore, useAuthStore, useSubscriptionStore, useAnnouncementStore, useAdminSettingsStore } from '@/stores'
import { getSetupStatus } from '@/api/setup'
import { updateFavicon } from '@/utils/branding'

const router = useRouter()
const route = useRoute()
const appStore = useAppStore()
const authStore = useAuthStore()
const subscriptionStore = useSubscriptionStore()
const announcementStore = useAnnouncementStore()
const adminSettingsStore = useAdminSettingsStore()

function updateDocumentTitle() {
  const customMenuItems = [
    ...(appStore.cachedPublicSettings?.custom_menu_items ?? []),
    ...(authStore.isAdmin ? adminSettingsStore.customMenuItems : []),
  ]
  const resolvedRoute = route.path === '/purchase'
    ? {
        ...route,
        meta: {
          ...route.meta,
          titleKey: resolvePurchaseTitleKey(),
        },
      }
    : route
  document.title = resolveRouteDocumentTitle(resolvedRoute, appStore.siteName, customMenuItems)
}

function resolvePurchaseTitleKey(): string {
  if (appStore.billingMode === 'recharge_only') return 'nav.rechargeOnly'
  if (appStore.billingMode === 'subscription_only') return 'nav.subscriptionOnly'
  return 'nav.buySubscription'
}

// Watch for site settings changes and update favicon/title
watch(
  () => appStore.siteLogo,
  (newLogo) => {
    if (newLogo) {
      updateFavicon(newLogo)
    }
  },
  { immediate: true }
)

watch(
  [
    () => route.fullPath,
    () => route.meta.title,
    () => route.meta.titleKey,
    () => appStore.siteName,
    () => appStore.cachedPublicSettings?.custom_menu_items,
    () => appStore.subscriptionEnabled,
    () => appStore.paymentBalanceDisabled,
    () => authStore.isAdmin,
    () => adminSettingsStore.customMenuItems,
  ],
  updateDocumentTitle,
  { deep: true }
)

// Watch for authentication state and manage subscription data + announcements
function onVisibilityChange() {
  if (document.visibilityState === 'visible' && authStore.isAuthenticated) {
    announcementStore.fetchAnnouncements()
  }
}

watch(
  () => [authStore.isAuthenticated, appStore.subscriptionEnabled] as const,
  ([isAuthenticated, subscriptionEnabled], oldValue) => {
    const wasAuthenticated = oldValue?.[0]
    if (isAuthenticated) {
      if (subscriptionEnabled) {
        // User logged in and subscriptions are enabled: preload and start polling
        subscriptionStore.fetchActiveSubscriptions().catch((error) => {
          console.error('Failed to preload subscriptions:', error)
        })
        subscriptionStore.startPolling()
      } else {
        // Subscriptions disabled (recharge-only site): clear cache and stop polling
        subscriptionStore.clear()
      }

      if (wasAuthenticated === undefined || wasAuthenticated === false) {
        // Announcements: new login vs page refresh restore
        if (wasAuthenticated === false) {
          // New login: delay 3s then force fetch
          setTimeout(() => announcementStore.fetchAnnouncements(true), 3000)
        } else {
          // Page refresh restore (wasAuthenticated was undefined)
          announcementStore.fetchAnnouncements()
        }

        // Register visibility change listener
        document.addEventListener('visibilitychange', onVisibilityChange)
      }
    } else {
      // User logged out: clear data and stop polling
      subscriptionStore.clear()
      announcementStore.reset()
      document.removeEventListener('visibilitychange', onVisibilityChange)
    }
  },
  { immediate: true }
)

// Route change trigger (throttled by store)
router.afterEach(() => {
  if (authStore.isAuthenticated) {
    announcementStore.fetchAnnouncements()
  }
})

onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', onVisibilityChange)
})

onMounted(async () => {
  // Check if setup is needed
  try {
    const status = await getSetupStatus()
    if (status.needs_setup && route.path !== '/setup') {
      router.replace('/setup')
      return
    }
  } catch {
    // If setup endpoint fails, assume normal mode and continue
  }

  // Load public settings into appStore (will be cached for other components)
  await appStore.fetchPublicSettings()

  // Re-resolve document title now that site settings are available
  updateDocumentTitle()
})
</script>

<template>
  <NavigationProgress />
  <RouterView />
  <Toast />
  <AnnouncementPopup />
</template>
