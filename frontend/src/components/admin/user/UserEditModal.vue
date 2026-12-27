<template>
  <BaseDialog
    :show="show"
    :title="t('admin.users.editUser')"
    width="normal"
    @close="$emit('close')"
  >
    <form v-if="user" id="edit-user-form" @submit.prevent="handleUpdateUser" class="space-y-5">
      <div>
        <label class="input-label">{{ t('admin.users.email') }}</label>
        <input v-model="form.email" type="email" class="input" />
      </div>
      <div>
        <label class="input-label">{{ t('admin.users.password') }}</label>
        <div class="flex gap-2">
          <div class="relative flex-1">
            <input v-model="form.password" type="text" class="input pr-10" :placeholder="t('admin.users.enterNewPassword')" />
            <button v-if="form.password" type="button" @click="copyPassword" class="absolute right-2 top-1/2 -translate-y-1/2 rounded-lg p-1 transition-colors hover:bg-gray-100 dark:hover:bg-dark-700" :class="passwordCopied ? 'text-green-500' : 'text-gray-400'">
              <svg v-if="passwordCopied" class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="2"><path stroke-linecap="round" stroke-linejoin="round" d="M5 13l4 4L19 7" /></svg>
              <svg v-else class="h-4 w-4" fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="1.5"><path stroke-linecap="round" stroke-linejoin="round" d="M15.666 3.888A2.25 2.25 0 0013.5 2.25h-3c-1.03 0-1.9.693-2.166 1.638m7.332 0c.055.194.084.4.084.612v0a.75.75 0 01-.75.75H9a.75.75 0 01-.75-.75v0c0-.212.03-.418.084-.612m7.332 0c.646.049 1.288.11 1.927.184 1.1.128 1.907 1.077 1.907 2.185V19.5a2.25 2.25 0 01-2.25 2.25H6.75A2.25 2.25 0 014.5 19.5V6.257c0-1.108.806-2.057 1.907-2.185a48.208 48.208 0 011.927-.184" /></svg>
            </button>
          </div>
          <button type="button" @click="generatePassword" class="btn btn-secondary px-3">
            <Icon name="refresh" size="md" />
          </button>
        </div>
      </div>
      <div>
        <label class="input-label">{{ t('admin.users.username') }}</label>
        <input v-model="form.username" type="text" class="input" />
      </div>
      <div>
        <label class="input-label">{{ t('admin.users.form.roleLabel') }}</label>
        <Select v-model="form.role" :options="roleOptions" />
      </div>
      <div>
        <label class="input-label">{{ t('admin.users.notes') }}</label>
        <textarea v-model="form.notes" rows="3" class="input"></textarea>
      </div>
      <div>
        <label class="input-label">{{ t('admin.users.tags.fieldLabel') }}</label>
        <div v-if="availableTags.length === 0" class="rounded-lg border border-dashed border-gray-300 px-3 py-2 text-sm text-gray-500 dark:border-dark-600 dark:text-dark-400">
          {{ t('admin.users.tags.empty') }}
        </div>
        <div v-else class="flex max-h-32 flex-wrap gap-2 overflow-y-auto rounded-lg border border-gray-200 p-2 dark:border-dark-700">
          <label
            v-for="tag in availableTags"
            :key="tag.id"
            class="inline-flex cursor-pointer items-center gap-2 rounded-full border px-3 py-1.5 text-sm transition-colors"
            :class="form.tag_ids.includes(tag.id) ? 'border-primary-300 bg-primary-50 text-primary-700 dark:border-primary-700 dark:bg-primary-900/30 dark:text-primary-200' : 'border-gray-200 text-gray-600 hover:border-primary-200 dark:border-dark-600 dark:text-dark-300'"
          >
            <input v-model="form.tag_ids" type="checkbox" class="h-3.5 w-3.5 rounded border-gray-300 text-primary-600 focus:ring-primary-500" :value="tag.id" />
            <span>{{ tag.name }}</span>
          </label>
        </div>
      </div>
      <div>
        <label class="input-label">{{ t('admin.users.columns.concurrency') }}</label>
        <input
          v-model.number="form.concurrency"
          type="number"
          min="0"
          step="1"
          class="input"
        />
        <p class="input-hint">{{ t('admin.users.concurrencyHint') }}</p>
      </div>
      <div>
        <label class="input-label">{{ t('admin.users.form.rpmLimit') }}</label>
        <input
          v-model.number="form.rpm_limit"
          type="number"
          min="0"
          step="1"
          class="input"
          :placeholder="t('admin.users.form.rpmLimitPlaceholder')"
        />
        <p class="input-hint">{{ t('admin.users.form.rpmLimitHint') }}</p>
      </div>
      <UserAttributeForm v-model="form.customAttributes" :user-id="user?.id" />
    </form>
    <template #footer>
      <div class="flex justify-end gap-3">
        <button @click="$emit('close')" type="button" class="btn btn-secondary">{{ t('common.cancel') }}</button>
        <button type="submit" form="edit-user-form" :disabled="submitting" class="btn btn-primary">
          {{ submitting ? t('admin.users.updating') : t('common.update') }}
        </button>
      </div>
    </template>
  </BaseDialog>

  <!-- 角色提升为管理员时后端要求 step-up 2FA，弹出 TOTP 验证后自动重试 -->
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, ref, reactive, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import { useClipboard } from '@/composables/useClipboard'
import { adminAPI } from '@/api/admin'
import type { AdminUser, CanonicalUserRole, UserAttributeValuesMap, UserTag } from '@/types'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Select from '@/components/common/Select.vue'
import UserAttributeForm from '@/components/user/UserAttributeForm.vue'
import Icon from '@/components/icons/Icon.vue'
import { useStepUp, isStepUpBlocked, isStepUpCancelled, stepUpBlockedMessageKey } from '@/composables/useStepUp'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'

const CANONICAL_ROLES: CanonicalUserRole[] = ['user', 'admin', 'ops', 'business', 'support']
const CANONICAL_ROLE_SET = new Set<string>(CANONICAL_ROLES)

const props = defineProps<{ show: boolean; user: AdminUser | null }>()
const emit = defineEmits(['close', 'success'])
const { t } = useI18n()
const appStore = useAppStore()
const { copyToClipboard } = useClipboard()

const submitting = ref(false)
const passwordCopied = ref(false)
const availableTags = ref<UserTag[]>([])
const form = reactive({
  email: '',
  password: '',
  username: '',
  notes: '',
  role: 'user',
  tag_ids: [] as number[],
  concurrency: 1,
  rpm_limit: 0,
  customAttributes: {} as UserAttributeValuesMap
})

// 老用户若持有旧别名角色（如 operator、客服），在下拉框中原样展示，未修改时不传给后端。
const legacyRoleOption = computed(() => {
  const current = (props.user?.role || '').trim()
  return current && !CANONICAL_ROLE_SET.has(current) ? current : ''
})

const roleOptions = computed(() => {
  const options = CANONICAL_ROLES.map((role) => ({
    value: role as string,
    label: t(`admin.users.roles.${role}`)
  }))
  if (legacyRoleOption.value) {
    return [{ value: legacyRoleOption.value, label: legacyRoleOption.value }, ...options]
  }
  return options
})

watch(
  () => props.user,
  (u) => {
    if (u) {
      Object.assign(form, {
        email: u.email,
        password: '',
        username: u.username || '',
        notes: u.notes || '',
        role: u.role || 'user',
        tag_ids: (u.tags || []).map((tag) => tag.id),
        concurrency: u.concurrency,
        rpm_limit: u.rpm_limit ?? 0,
        customAttributes: {}
      })
      passwordCopied.value = false
    }
  },
  { immediate: true }
)

watch(
  () => props.show,
  async (show) => {
    if (!show) return
    try {
      availableTags.value = await adminAPI.users.listTags()
    } catch (error) {
      console.error('Failed to load user tags:', error)
      availableTags.value = []
    }
  },
  { immediate: true }
)

const generatePassword = () => {
  const chars = 'ABCDEFGHJKLMNPQRSTUVWXYZabcdefghjkmnpqrstuvwxyz23456789!@#$%^&*'
  let p = ''
  for (let i = 0; i < 16; i++) p += chars.charAt(Math.floor(Math.random() * chars.length))
  form.password = p
}
const copyPassword = async () => {
  if (form.password && (await copyToClipboard(form.password, t('admin.users.passwordCopied')))) {
    passwordCopied.value = true
    setTimeout(() => (passwordCopied.value = false), 2000)
  }
}

const stepUp = useStepUp()

const isValidNonNegativeInteger = (val: unknown): val is number => {
  return typeof val === 'number' && Number.isFinite(val) && Number.isInteger(val) && val >= 0
}

const handleUpdateUser = async () => {
  if (!props.user) return
  if (!form.email.trim()) {
    appStore.showError(t('admin.users.emailRequired'))
    return
  }
  if (!isValidNonNegativeInteger(form.concurrency)) {
    appStore.showError(t('admin.users.concurrencyNonNegative'))
    return
  }
  const userId = props.user.id
  const originalRole = props.user.role || 'user'
  submitting.value = true
  try {
    const data: any = {
      email: form.email,
      username: form.username,
      notes: form.notes,
      tag_ids: form.tag_ids,
      concurrency: form.concurrency,
      rpm_limit: form.rpm_limit
    }
    if (form.role !== originalRole) {
      data.role = form.role
    }
    if (form.password.trim()) data.password = form.password.trim()
    // 提升为管理员属敏感操作：后端返回 STEP_UP_REQUIRED 时弹 TOTP 验证并重试
    await stepUp.run(() => adminAPI.users.update(userId, data))
    if (Object.keys(form.customAttributes).length > 0) {
      await adminAPI.userAttributes.updateUserAttributeValues(userId, form.customAttributes)
    }
    appStore.showSuccess(t('admin.users.userUpdated'))
    emit('success')
    emit('close')
  } catch (e: any) {
    if (isStepUpCancelled(e)) {
      // 用户主动取消二次验证：静默返回，表单保持打开。
    } else if (isStepUpBlocked(e)) {
      appStore.showError(t(stepUpBlockedMessageKey(e)))
    } else {
      appStore.showError(e?.message || e?.response?.data?.detail || t('admin.users.failedToUpdate'))
    }
  } finally {
    submitting.value = false
  }
}
</script>
