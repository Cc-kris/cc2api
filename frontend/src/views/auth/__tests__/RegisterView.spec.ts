import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import RegisterView from '@/views/auth/RegisterView.vue'

const { getPublicSettingsMock, registerMock, showErrorMock, pushMock, verifyActionMock, appStoreState } = vi.hoisted(() => ({
  getPublicSettingsMock: vi.fn(),
  registerMock: vi.fn(),
  showErrorMock: vi.fn(),
  pushMock: vi.fn(),
  verifyActionMock: vi.fn(),
  appStoreState: { cachedPublicSettings: null as Record<string, unknown> | null }
}))

const publicSettings = {
  registration_enabled: true,
  email_verify_enabled: false,
  promo_code_enabled: false,
  invitation_code_enabled: false,
  turnstile_enabled: true,
  turnstile_site_key: 'site-key',
  site_name: 'Sub2API',
  linuxdo_oauth_enabled: false,
  wechat_oauth_enabled: false,
  oidc_oauth_enabled: false,
  github_oauth_enabled: false,
  google_oauth_enabled: false,
  registration_email_suffix_whitelist: [],
  login_agreement_enabled: false
}

vi.mock('vue-router', () => ({
  useRouter: () => ({ push: pushMock }),
  useRoute: () => ({ query: {} })
}))

vi.mock('vue-i18n', async (importOriginal) => {
  const actual = await importOriginal<typeof import('vue-i18n')>()
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
      locale: { value: 'zh-CN' }
    })
  }
})

vi.mock('@/stores', () => ({
  useAuthStore: () => ({ register: registerMock }),
  useAppStore: () => ({
    get cachedPublicSettings() {
      return appStoreState.cachedPublicSettings
    },
    showError: showErrorMock,
    showSuccess: vi.fn(),
    showWarning: vi.fn()
  })
}))

vi.mock('@/api/auth', () => ({
  getPublicSettings: () => getPublicSettingsMock(),
  isWeChatWebOAuthEnabled: (s: any) => Boolean(s?.wechat_oauth_enabled),
  validatePromoCode: vi.fn().mockResolvedValue({ valid: true, bonus_amount: 5 }),
  validateInvitationCode: vi.fn()
}))

vi.mock('@/utils/oauthAffiliate', () => ({
  clearAffiliateReferralCode: vi.fn(),
  clearAllAffiliateReferralCodes: vi.fn(),
  loadAffiliateReferralCode: () => '',
  resolveAffiliateReferralCode: () => ''
}))

vi.mock('@/utils/wechatEnv', () => ({
  isWeChatWebOAuthEnabled: () => false
}))

function mountRegister() {
  return mount(RegisterView, {
    global: {
      stubs: {
        AuthLayout: { template: '<div><slot /><slot name="footer" /></div>' },
        Icon: true,
        TurnstileWidget: {
          template: '<div data-testid="turnstile-widget" />',
          methods: { verifyAction: verifyActionMock, reset: vi.fn() }
        },
        LoginAgreementPrompt: true,
        EmailOAuthButtons: true,
        LinuxDoOAuthSection: true,
        WechatOAuthSection: true,
        OidcOAuthSection: true,
        RouterLink: { template: '<a><slot /></a>' }
      }
    }
  })
}

describe('RegisterView', () => {
  beforeEach(() => {
    getPublicSettingsMock.mockReset()
    registerMock.mockReset()
    showErrorMock.mockReset()
    pushMock.mockReset()
    verifyActionMock.mockReset()
    appStoreState.cachedPublicSettings = null
    sessionStorage.removeItem('register_data')
    verifyActionMock.mockResolvedValue({ token: 'ticket', randstr: 'randstr' })
    getPublicSettingsMock.mockResolvedValue(publicSettings)
    registerMock.mockResolvedValue({})
  })

  it.each([
    ['', 'auth.confirmPasswordRequired'],
    ['different-password', 'auth.passwordsDoNotMatch']
  ])('blocks invalid confirmation %j before captcha and allows correction', async (confirmation, error) => {
    getPublicSettingsMock.mockResolvedValueOnce({
      ...publicSettings,
      turnstile_enabled: false,
      tencent_captcha_enabled: true,
      tencent_captcha_app_id: 'app-id'
    })
    const wrapper = mountRegister()
    await flushPromises()
    await wrapper.get('#email').setValue('user@example.com')
    await wrapper.get('#password').setValue('secret-123')
    await wrapper.get('#confirmPassword').setValue(confirmation)
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(showErrorMock).toHaveBeenCalledWith(error)
    expect(wrapper.get('#confirmPassword').classes()).toContain('input-error')
    expect(registerMock).not.toHaveBeenCalled()
    expect(verifyActionMock).not.toHaveBeenCalled()
    expect(pushMock).not.toHaveBeenCalled()
    expect(sessionStorage.getItem('register_data')).toBeNull()

    await wrapper.get('#confirmPassword').setValue('secret-123')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(wrapper.get('#confirmPassword').classes()).not.toContain('input-error')
    expect(verifyActionMock).toHaveBeenCalledOnce()
    expect(registerMock).toHaveBeenCalledWith({
      email: 'user@example.com',
      password: 'secret-123',
      turnstile_token: undefined,
      tencent_captcha_ticket: 'ticket',
      tencent_captcha_randstr: 'randstr',
      promo_code: undefined,
      invitation_code: undefined
    })
    expect(pushMock).toHaveBeenCalledWith('/dashboard')
  })

  it('requires matching confirmation before storing only the registration fields for email verification', async () => {
    getPublicSettingsMock.mockResolvedValueOnce({
      ...publicSettings,
      turnstile_enabled: false,
      email_verify_enabled: true
    })
    const wrapper = mountRegister()
    await flushPromises()
    await wrapper.get('#email').setValue('user@example.com')
    await wrapper.get('#password').setValue('secret-123')
    await wrapper.get('#confirmPassword').setValue('different-password')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(sessionStorage.getItem('register_data')).toBeNull()
    expect(pushMock).not.toHaveBeenCalled()

    await wrapper.get('#confirmPassword').setValue('secret-123')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(JSON.parse(sessionStorage.getItem('register_data')!)).toEqual({
      email: 'user@example.com',
      password: 'secret-123'
    })
    expect(pushMock).toHaveBeenCalledWith('/email-verify')
    expect(registerMock).not.toHaveBeenCalled()
  })

  it('shows localized EMAIL_BLOCKED error message when registration is rejected by blacklist', async () => {
    getPublicSettingsMock.mockResolvedValueOnce({
      ...publicSettings,
      turnstile_enabled: false
    })
    registerMock.mockRejectedValueOnce({
      status: 400,
      reason: 'EMAIL_BLOCKED',
      message: 'this email address is not allowed'
    })

    const wrapper = mountRegister()
    await flushPromises()
    await wrapper.get('#email').setValue('blocked@gmail.com')
    await wrapper.get('#password').setValue('secret-123')
    await wrapper.get('#confirmPassword').setValue('secret-123')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(showErrorMock).toHaveBeenCalledWith('auth.errors.EMAIL_BLOCKED')
    expect(pushMock).not.toHaveBeenCalled()
  })

  it('shows optional affiliate referral code input when affiliate_enabled is true and invitation code is disabled', async () => {
    getPublicSettingsMock.mockResolvedValueOnce({
      ...publicSettings,
      turnstile_enabled: false,
      invitation_code_enabled: false,
      affiliate_enabled: true
    })

    const wrapper = mountRegister()
    await flushPromises()

    const field = wrapper.find('[data-testid="affiliate-invitation-field"]')
    expect(field.exists()).toBe(true)
    expect(field.text()).toContain('common.optional')
    await wrapper.get('#email').setValue('user@example.com')
    await wrapper.get('#password').setValue('secret-123')
    await wrapper.get('#confirmPassword').setValue('secret-123')
    await wrapper.get('#affiliate_code').setValue('AFF789')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()

    expect(registerMock).toHaveBeenCalledWith(expect.objectContaining({
      aff_code: 'AFF789'
    }))
  })

  it('does not flicker promo code field before public settings resolve', async () => {
    let resolveSettings!: (v: unknown) => void
    getPublicSettingsMock.mockReturnValueOnce(new Promise((resolve) => {
      resolveSettings = resolve
    }))

    const wrapper = mountRegister()
    expect(wrapper.find('#promo_code').exists()).toBe(false)

    resolveSettings({ ...publicSettings, promo_code_enabled: true })
    await flushPromises()
    expect(wrapper.find('#promo_code').exists()).toBe(true)
  })

  it('shows promo code field immediately when cachedPublicSettings enables it', async () => {
    appStoreState.cachedPublicSettings = { promo_code_enabled: true }
    getPublicSettingsMock.mockReturnValueOnce(new Promise(() => {}))

    const wrapper = mountRegister()
    expect(wrapper.find('#promo_code').exists()).toBe(true)
  })

  it('forwards promoCode prop to all OAuth registration components', async () => {
    getPublicSettingsMock.mockResolvedValueOnce({
      ...publicSettings,
      promo_code_enabled: true,
      github_oauth_enabled: true,
      google_oauth_enabled: true,
      linuxdo_oauth_enabled: true,
      wechat_oauth_enabled: true,
      oidc_oauth_enabled: true,
    })

    const stubWithPromo = (name: string) => ({
      name,
      props: ['promoCode'],
      template: `<div :data-testid="'oauth-' + '${name}'" :data-promo="promoCode" />`,
    })

    const wrapper = mount(RegisterView, {
      global: {
        stubs: {
          AuthLayout: { template: '<div><slot /><slot name="footer" /></div>' },
          Icon: true,
          TurnstileWidget: true,
          LoginAgreementPrompt: true,
          EmailOAuthButtons: stubWithPromo('email'),
          LinuxDoOAuthSection: stubWithPromo('linuxdo'),
          WechatOAuthSection: stubWithPromo('wechat'),
          OidcOAuthSection: stubWithPromo('oidc'),
          RouterLink: { template: '<a><slot /></a>' },
        },
      },
    })
    await flushPromises()

    await wrapper.get('#promo_code').setValue('SAVE20')
    await flushPromises()

    for (const name of ['email', 'linuxdo', 'wechat', 'oidc']) {
      expect(wrapper.get(`[data-testid="oauth-${name}"]`).attributes('data-promo')).toBe('SAVE20')
    }
  })
})
