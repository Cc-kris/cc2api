import { beforeEach, describe, expect, it, vi } from "vitest";
import { defineComponent, h } from "vue";
import { flushPromises, mount } from "@vue/test-utils";
import { createI18n } from "vue-i18n";
import { BUILTIN_PLATFORM_CATALOG, resetPlatformCatalog, setPlatformCatalog } from "@/constants/platformCatalog";
import en from "@/i18n/locales/en";
import zh from "@/i18n/locales/zh";

import SettingsView from "../SettingsView.vue";

const {
  getSettings,
  updateSettings,
  getWebSearchEmulationConfig,
  updateWebSearchEmulationConfig,
  getAdminApiKey,
  getOverloadCooldownSettings,
  getRateLimit429CooldownSettings,
  updateRateLimit429CooldownSettings,
  getPanelRateLimitSettings,
  updatePanelRateLimitSettings,
  getStreamTimeoutSettings,
  getRectifierSettings,
  getBetaPolicySettings,
  getGroups,
  listProxies,
  getProviders,
  getUserById,
  listUsers,
  updateProvider,
  createProvider,
  deleteProvider,
  fetchPublicSettings,
  adminSettingsFetch,
  showError,
  showSuccess,
} = vi.hoisted(() => ({
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  getWebSearchEmulationConfig: vi.fn(),
  updateWebSearchEmulationConfig: vi.fn(),
  getAdminApiKey: vi.fn(),
  getOverloadCooldownSettings: vi.fn(),
  getRateLimit429CooldownSettings: vi.fn(),
  updateRateLimit429CooldownSettings: vi.fn(),
  getPanelRateLimitSettings: vi.fn(),
  updatePanelRateLimitSettings: vi.fn(),
  getStreamTimeoutSettings: vi.fn(),
  getRectifierSettings: vi.fn(),
  getBetaPolicySettings: vi.fn(),
  getGroups: vi.fn(),
  listProxies: vi.fn(),
  getProviders: vi.fn(),
  getUserById: vi.fn(),
  listUsers: vi.fn(),
  updateProvider: vi.fn(),
  createProvider: vi.fn(),
  deleteProvider: vi.fn(),
  fetchPublicSettings: vi.fn(),
  adminSettingsFetch: vi.fn(),
  showError: vi.fn(),
  showSuccess: vi.fn(),
}));

const localeRef = vi.hoisted(() => ({ value: "zh-CN" }));
const useRealI18n = vi.hoisted(() => ({ enabled: false }));

vi.mock("@/api", () => ({
  adminAPI: {
    settings: {
      getSettings,
      updateSettings,
      getWebSearchEmulationConfig,
      updateWebSearchEmulationConfig,
      getAdminApiKey,
      getOverloadCooldownSettings,
      getRateLimit429CooldownSettings,
      updateRateLimit429CooldownSettings,
      getPanelRateLimitSettings,
      updatePanelRateLimitSettings,
      getStreamTimeoutSettings,
      getRectifierSettings,
      getBetaPolicySettings,
      getRegistrationEmailBlacklist: vi.fn().mockResolvedValue({ emails: [], max: 20000 }),
    },
    groups: {
      getAll: getGroups,
    },
    proxies: {
      list: listProxies,
    },
    users: {
      getById: getUserById,
      list: listUsers,
    },
    payment: {
      getProviders,
      updateProvider,
      createProvider,
      deleteProvider,
    },
  },
}));

vi.mock("@/stores", () => ({
  useAppStore: () => ({
    showError,
    showSuccess,
    showWarning: vi.fn(),
    showInfo: vi.fn(),
    fetchPublicSettings,
  }),
}));

vi.mock("@/stores/adminSettings", () => ({
  useAdminSettingsStore: () => ({
    fetch: adminSettingsFetch,
  }),
}));

vi.mock("@/composables/useClipboard", () => ({
  useClipboard: () => ({
    copyToClipboard: vi.fn(),
  }),
}));

vi.mock("@/utils/apiError", () => ({
  extractApiErrorMessage: () => "error",
}));

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  const translations: Record<string, string> = {
    "admin.settings.openaiFastPolicy.summaryTarget": "目标模型 → {action}；其他模型 → {fallback}",
    "admin.settings.openaiFastPolicy.summaryAllModels": "全部模型 → {action}",
    "admin.settings.openaiFastPolicy.summaryNoFallback": "无回退",
    "admin.settings.openaiFastPolicy.actionFilter": "过滤",
    "admin.settings.openaiFastPolicy.actionPass": "透传",
    "admin.settings.openaiFastPolicy.actionBlock": "拦截",
    "admin.settings.wechatConnect.title": "微信登录",
    "admin.settings.wechatConnect.description": "用于微信开放平台或公众号/小程序的第三方登录配置。",
    "admin.settings.wechatConnect.enabledLabel": "启用微信登录",
    "admin.settings.wechatConnect.enabledHint": "开启后可使用微信第三方登录回调与授权配置。",
    "admin.settings.wechatConnect.appIdLabel": "AppID",
    "admin.settings.wechatConnect.appIdPlaceholder": "微信开放平台 AppID",
    "admin.settings.wechatConnect.appSecretLabel": "AppSecret",
    "admin.settings.wechatConnect.appSecretConfiguredPlaceholder": "密钥已配置，留空以保留当前值。",
    "admin.settings.wechatConnect.appSecretPlaceholder": "微信开放平台 AppSecret",
    "admin.settings.wechatConnect.appSecretConfiguredHint": "密钥已配置，留空以保留当前值。",
    "admin.settings.wechatConnect.appSecretHint": "填写后会覆盖当前微信密钥。",
    "admin.settings.wechatConnect.modeLabel": "模式",
    "admin.settings.wechatConnect.openModeLabel": "非微信环境使用开放平台",
    "admin.settings.wechatConnect.openModeHint": "浏览器不在微信内时，自动走开放平台扫码授权。",
    "admin.settings.wechatConnect.mpModeLabel": "微信环境使用公众号",
    "admin.settings.wechatConnect.mpModeHint": "浏览器在微信内时，自动走公众号授权。",
    "admin.settings.wechatConnect.redirectUrlLabel": "回调地址",
    "admin.settings.wechatConnect.redirectUrlPlaceholder": "https://your-site.com/api/v1/auth/oauth/wechat/callback",
    "admin.settings.wechatConnect.generateAndCopy": "使用当前站点生成并复制",
    "admin.settings.wechatConnect.redirectUrlSetAndCopied": "已使用当前站点生成回调地址并复制到剪贴板",
    "admin.settings.wechatConnect.frontendRedirectUrlLabel": "前端回调地址",
    "admin.settings.wechatConnect.frontendRedirectUrlPlaceholder": "/auth/wechat/callback",
    "admin.settings.wechatConnect.frontendRedirectUrlHint": "通常用于前端路由回调地址，需与后端配置保持一致。",
    "admin.settings.authSourceDefaults.title": "认证来源默认值",
    "admin.settings.authSourceDefaults.description": "按注册来源配置新用户默认余额、并发、订阅与授权策略。",
    "admin.settings.authSourceDefaults.requireEmailLabel": "第三方注册强制补充邮箱",
    "admin.settings.authSourceDefaults.requireEmailHint": "启用后，Linux DO、OIDC、微信注册缺少邮箱时必须先补充邮箱地址。",
    "admin.settings.authSourceDefaults.enabledHint": "以下默认值会在该来源注册新用户时发放；首次绑定时授权仅作用于已有账号绑定该来源。",
    "admin.settings.authSourceDefaults.sources.email.title": "邮箱注册",
    "admin.settings.authSourceDefaults.sources.email.description": "适用于邮箱密码注册的新用户默认配额。",
    "admin.settings.authSourceDefaults.sources.linuxdo.title": "Linux DO 登录",
    "admin.settings.authSourceDefaults.sources.linuxdo.description": "适用于 Linux DO 第三方注册的新用户默认配额。",
    "admin.settings.authSourceDefaults.sources.oidc.title": "OIDC 登录",
    "admin.settings.authSourceDefaults.sources.oidc.description": "适用于 OIDC 第三方注册的新用户默认配额。",
    "admin.settings.authSourceDefaults.sources.wechat.title": "微信登录",
    "admin.settings.authSourceDefaults.sources.wechat.description": "适用于微信第三方注册的新用户默认配额。",
    "admin.settings.authSourceDefaults.grantOnFirstBindLabel": "首次绑定时授权",
    "admin.settings.authSourceDefaults.grantOnFirstBindHint": "已有账号首次绑定该来源时发放默认权益。",
    "admin.settings.authSourceDefaults.defaultSubscriptionsLabel": "默认订阅",
    "admin.settings.authSourceDefaults.defaultSubscriptionsHint": "仅对当前认证来源生效，未配置时不追加来源专属订阅。",
    "admin.settings.authSourceDefaults.noSourceSubscriptions": "当前来源未配置专属默认订阅。",
    "admin.settings.paymentVisibleMethods.methodLabel": "{title} 可见方式",
    "admin.settings.paymentVisibleMethods.methodHint": "控制前台结算页是否展示该方式，以及展示时使用的来源键。",
    "admin.settings.paymentVisibleMethods.sourceLabel": "支付来源",
    "admin.settings.paymentVisibleMethods.sourceHint": "启用后必须明确选择一个来源；未配置状态不会对外展示该支付方式。",
    "admin.settings.paymentVisibleMethods.sourceRequiredError": "{title} 已启用，请先选择支付来源。",
    "admin.settings.payment.configGuide": "查看支付配置说明",
    "admin.settings.payment.findProvider": "查看支持的支付方式",
    "admin.settings.openaiExperimentalScheduler.title": "OpenAI 实验调度策略",
    "admin.settings.openaiExperimentalScheduler.description": "默认关闭。开启后仅影响本网关在 OpenAI 账号间的实验性调度选择逻辑，不代表上游 OpenAI 官方能力。",
    "admin.settings.security.passkeyDeploymentHint":
      "请由服务器运维在部署配置中将 webauthn.enabled 设为 true，填写 webauthn.rp_id（仅域名）与 webauthn.rp_origins（完整 HTTPS 来源），然后重启服务。",
    "admin.settings.site.uploadImage": "上传图片",
    "admin.settings.site.remove": "移除",
    "admin.settings.balanceNotify.excludedUsers": "排除名单",
    "admin.settings.balanceNotify.searchPlaceholder": "输入用户邮箱或用户名添加排除账号",
    "admin.settings.balanceNotify.excludedUsersEmpty": "暂无排除账号",
    "common.delete": "删除",
    "admin.settings.platformQuota.platform": "平台",
    "admin.settings.platformQuota.daily": "日限额 (USD)",
    "admin.settings.platformQuota.weekly": "周限额 (USD)",
    "admin.settings.platformQuota.monthly": "月限额 (USD, 30天滚动)",
    "admin.settings.platformQuota.placeholder": "不限",
    "admin.settings.defaults.defaultPlatformQuotas": "默认平台限额（注册时分配）",
    "admin.settings.defaults.defaultPlatformQuotasHint": "新用户注册时自动写入平台限额记录；已有用户不受影响。留空 = 该平台该窗口不限制。",
    "admin.settings.defaults.platformQuotaNotice": "月限额为 30 天滚动窗口，非自然月",
    "admin.settings.authSourceDefaults.platformQuotasOverride": "平台限额覆盖",
    "admin.settings.authSourceDefaults.platformQuotasOverrideHint": "留空的字段继承「系统默认平台限额」；填 0 表示禁止该窗口使用。",
  };
  return {
    ...actual,
    useI18n: (...args: Parameters<typeof actual.useI18n>) => useRealI18n.enabled ? actual.useI18n(...args) : ({
      t: (key: string, params?: Record<string, string>) =>
        (translations[key] ?? key).replace(/\{(\w+)\}/g, (_, token) => params?.[token] ?? `{${token}}`),
      locale: localeRef,
    }),
  };
});

const AppLayoutStub = { template: "<div><slot /></div>" };
const ToggleStub = defineComponent({
  props: {
    modelValue: {
      type: Boolean,
      default: false,
    },
  },
  emits: ["update:modelValue"],
  inheritAttrs: false,
  setup(props, { attrs, emit }) {
    return () =>
      h("input", {
        ...attrs,
        class: "toggle-stub",
        type: "checkbox",
        checked: props.modelValue,
        onChange: (event: Event) => {
          emit("update:modelValue", (event.target as HTMLInputElement).checked);
        },
      });
  },
});

const SelectStub = defineComponent({
  props: {
    modelValue: {
      type: [String, Number, Boolean, null],
      default: "",
    },
    options: {
      type: Array,
      default: () => [],
    },
    placeholder: {
      type: String,
      default: "",
    },
  },
  emits: ["update:modelValue", "change"],
  setup(props, { emit }) {
    const onChange = (event: Event) => {
      const target = event.target as HTMLSelectElement;
      emit("update:modelValue", target.value);
      const option =
        (props.options as Array<Record<string, unknown>>).find(
          (item) => String(item.value ?? "") === target.value,
        ) ?? null;
      emit("change", target.value, option);
    };

    return () =>
      h(
        "select",
        {
          class: "select-stub",
          value: props.modelValue ?? "",
          "data-placeholder": props.placeholder,
          onChange,
        },
        (props.options as Array<Record<string, unknown>>).map((option) =>
          h(
            "option",
            {
              key: `${String(option.value ?? "")}:${String(option.label ?? "")}`,
              value: option.value as string,
            },
            String(option.label ?? ""),
          ),
        ),
      );
  },
});

const ImageUploadStub = defineComponent({
  props: {
    modelValue: {
      type: String,
      default: "",
    },
    uploadLabel: {
      type: String,
      default: "",
    },
    removeLabel: {
      type: String,
      default: "",
    },
    placeholder: {
      type: String,
      default: "",
    },
  },
  setup(props) {
    return () =>
      h("div", {
        class: "image-upload-stub",
        "data-model-value": props.modelValue,
        "data-upload-label": props.uploadLabel,
        "data-remove-label": props.removeLabel,
        "data-placeholder": props.placeholder,
      });
  },
});

const baseSettingsResponse = {
  registration_enabled: true,
  email_verify_enabled: false,
  registration_email_suffix_whitelist: [],
  promo_code_enabled: true,
  invitation_code_enabled: false,
  password_reset_enabled: false,
  totp_enabled: false,
  totp_encryption_key_configured: false,
  passkey_enabled: true,
  passkey_configured: true,
  passkey_rp_id: "sub3.nebula-spaces.com",
  passkey_rp_origins: ["https://sub3.nebula-spaces.com"],
  session_binding_enabled: false,
  default_balance: 0,
  default_concurrency: 1,
  default_subscriptions: [],
  site_name: "Sub2API",
  site_logo: "",
  site_subtitle: "",
  api_base_url: "",
  contact_info: "",
  doc_url: "",
  home_content: "",
  hide_ccs_import_button: false,
  table_default_page_size: 20,
  table_page_size_options: [10, 20, 50, 100],
  backend_mode_enabled: false,
  custom_menu_items: [],
  custom_endpoints: [],
  frontend_url: "",
  smtp_host: "",
  smtp_port: 587,
  smtp_username: "",
  smtp_password_configured: false,
  smtp_from_email: "",
  smtp_from_name: "",
  smtp_use_tls: true,
  announcement_translation_enabled: false,
  announcement_translation_base_url: "",
  announcement_translation_api_key_configured: false,
  announcement_translation_model: "",
  announcement_translation_timeout_seconds: 90,
  turnstile_enabled: false,
  turnstile_site_key: "",
  turnstile_secret_key_configured: false,
  tencent_captcha_enabled: false,
  tencent_captcha_app_id: "",
  tencent_captcha_app_secret_key_configured: false,
  tencent_captcha_cloud_secret_id_configured: false,
  tencent_captcha_cloud_secret_key_configured: false,
  tencent_captcha_region: "cn",
  aliyun_captcha_enabled: false,
  aliyun_captcha_access_key_id: "",
  aliyun_captcha_access_key_secret_configured: false,
  aliyun_captcha_scene_id: "",
  aliyun_captcha_prefix: "",
  aliyun_captcha_region: "cn",
  api_key_acl_trust_forwarded_ip: false,
  forwarded_client_ip_headers: [],
  linuxdo_connect_enabled: false,
  linuxdo_connect_client_id: "",
  linuxdo_connect_client_secret_configured: false,
  linuxdo_connect_redirect_url: "",
  wechat_connect_enabled: true,
  wechat_connect_app_id: "wx-app-id-123",
  wechat_connect_app_secret_configured: true,
  wechat_connect_open_enabled: false,
  wechat_connect_mp_enabled: true,
  wechat_connect_mode: "mp",
  wechat_connect_scopes: "",
  wechat_connect_redirect_url:
    "https://admin.example.com/api/v1/auth/oauth/wechat/callback",
  wechat_connect_frontend_redirect_url: "/auth/wechat/callback",
  oidc_connect_enabled: false,
  oidc_connect_provider_name: "OIDC",
  oidc_connect_client_id: "",
  oidc_connect_client_secret_configured: false,
  oidc_connect_issuer_url: "",
  oidc_connect_discovery_url: "",
  oidc_connect_authorize_url: "",
  oidc_connect_token_url: "",
  oidc_connect_userinfo_url: "",
  oidc_connect_jwks_url: "",
  oidc_connect_scopes: "openid email profile",
  oidc_connect_redirect_url: "",
  oidc_connect_frontend_redirect_url: "/auth/oidc/callback",
  oidc_connect_token_auth_method: "client_secret_post",
  oidc_connect_use_pkce: true,
  oidc_connect_validate_id_token: true,
  oidc_connect_allowed_signing_algs: "RS256,ES256,PS256",
  oidc_connect_clock_skew_seconds: 120,
  oidc_connect_require_email_verified: false,
  oidc_connect_userinfo_email_path: "",
  oidc_connect_userinfo_id_path: "",
  oidc_connect_userinfo_username_path: "",
  enable_model_fallback: false,
  fallback_model_anthropic: "",
  fallback_model_openai: "",
  fallback_model_gemini: "",
  fallback_model_antigravity: "",
  enable_identity_patch: false,
  identity_patch_prompt: "",
  ops_monitoring_enabled: false,
  ops_realtime_monitoring_enabled: false,
  ops_query_mode_default: "auto",
  ops_metrics_interval_seconds: 60,
  min_claude_code_version: "",
  max_claude_code_version: "",
  allow_ungrouped_key_scheduling: false,
  openai_ttft_mode: "semantic",
  enable_fingerprint_unification: true,
  enable_metadata_passthrough: false,
  enable_cch_signing: false,
  enable_anthropic_cache_ttl_1h_injection: false,
  rewrite_message_cache_control: false,
  enable_client_dateline_normalization: true,
  local_response_cache_enabled: false,
  antigravity_user_agent_version: "",
  openai_codex_user_agent: "",
  openai_codex_client_version: "",
  openai_codex_client_version_synced: "",
  openai_codex_version_auto_sync_enabled: true,
  payment_enabled: true,
  payment_min_amount: 1,
  payment_max_amount: 10000,
  payment_daily_limit: 50000,
  payment_order_timeout_minutes: 30,
  payment_max_pending_orders: 3,
  payment_enabled_types: [],
  payment_balance_disabled: false,
  payment_balance_recharge_multiplier: 1,
  payment_recharge_fee_rate: 0,
  payment_load_balance_strategy: "round-robin",
  payment_product_name_prefix: "",
  payment_product_name_suffix: "",
  payment_help_image_url: "",
  payment_help_text: "",
  payment_cancel_rate_limit_enabled: false,
  payment_cancel_rate_limit_max: 10,
  payment_cancel_rate_limit_window: 1,
  payment_cancel_rate_limit_unit: "day",
  payment_cancel_rate_limit_window_mode: "rolling",
  payment_visible_method_alipay_source: "alipay_direct",
  payment_visible_method_wxpay_source: "invalid-source",
  payment_visible_method_alipay_enabled: true,
  payment_visible_method_wxpay_enabled: true,
  openai_advanced_scheduler_enabled: false,
  balance_low_notify_enabled: false,
  balance_low_notify_threshold: 0,
  balance_low_notify_recharge_url: "",
  balance_low_notify_excluded_user_ids: [],
  subscription_expiry_notify_enabled: true,
  account_quota_notify_enabled: false,
  account_quota_notify_emails: [],
  openai_team_linked_resolver_enabled: true,
  // 平台限额嵌套字段（新后端契约）
  default_platform_quotas: {
    anthropic:   { daily: null, weekly: null, monthly: null },
    openai:      { daily: null, weekly: 12.5, monthly: null },
    gemini:      { daily: null, weekly: null, monthly: 200 },
    antigravity: { daily: null, weekly: null, monthly: null },
    grok:        { daily: null, weekly: null, monthly: null },
    seedace:     { daily: null, weekly: null, monthly: null },
    kimi:        { daily: null, weekly: null, monthly: null },
    zhipu:       { daily: null, weekly: null, monthly: null },
    deepseek:    { daily: null, weekly: null, monthly: null },
  },
};

function mountView(i18n?: ReturnType<typeof createI18n>) {
  return mount(SettingsView, {
    global: {
      plugins: i18n ? [i18n] : [],
      stubs: {
        AppLayout: AppLayoutStub,
        Select: SelectStub,
        Toggle: ToggleStub,
        Icon: true,
        ConfirmDialog: true,
        PaymentProviderList: true,
        PaymentProviderDialog: true,
        GroupBadge: true,
        GroupOptionItem: true,
        ProxySelector: true,
        ImageUpload: ImageUploadStub,
        BackupSettings: true,
        AdminAccessKeysSettings: true,
        RegistrationEmailBlacklistEditor: true,
        TotpStepUpDialog: true,
      },
    },
  });
}

async function openPaymentTab(wrapper: ReturnType<typeof mountView>) {
  const paymentTabButton = wrapper
    .findAll("button")
    .find((node) => node.text().includes("admin.settings.tabs.payment"));

  expect(paymentTabButton).toBeDefined();
  await paymentTabButton?.trigger("click");
  await flushPromises();
}

async function openSecurityTab(wrapper: ReturnType<typeof mountView>) {
  const securityTabButton = wrapper
    .findAll("button")
    .find((node) => node.text().includes("admin.settings.tabs.security"));

  expect(securityTabButton).toBeDefined();
  await securityTabButton?.trigger("click");
  await flushPromises();
}

async function openEmailTab(wrapper: ReturnType<typeof mountView>) {
  const emailTabButton = wrapper
    .findAll("button")
    .find((node) => node.text().includes("admin.settings.tabs.email"));

  expect(emailTabButton).toBeDefined();
  await emailTabButton?.trigger("click");
  await flushPromises();
}

async function openUsersTab(wrapper: ReturnType<typeof mountView>) {
  const usersTabButton = wrapper
    .findAll("button")
    .find((node) => node.text().includes("admin.settings.tabs.users"));

  expect(usersTabButton).toBeDefined();
  await usersTabButton?.trigger("click");
  await flushPromises();
}

async function openGatewayTab(wrapper: ReturnType<typeof mountView>) {
  const gatewayTabButton = wrapper
    .findAll("button")
    .find((node) => node.text().includes("admin.settings.tabs.gateway"));

  expect(gatewayTabButton).toBeDefined();
  await gatewayTabButton?.trigger("click");
  await flushPromises();
}

describe("admin SettingsView payment visible method controls", () => {
  beforeEach(() => {
    getSettings.mockReset();
    updateSettings.mockReset();
    getWebSearchEmulationConfig.mockReset();
    updateWebSearchEmulationConfig.mockReset();
    getAdminApiKey.mockReset();
    getOverloadCooldownSettings.mockReset();
    getRateLimit429CooldownSettings.mockReset();
    updateRateLimit429CooldownSettings.mockReset();
    getPanelRateLimitSettings.mockReset();
    updatePanelRateLimitSettings.mockReset();
    getStreamTimeoutSettings.mockReset();
    getRectifierSettings.mockReset();
    getBetaPolicySettings.mockReset();
    getGroups.mockReset();
    listProxies.mockReset();
    getProviders.mockReset();
    getUserById.mockReset();
    listUsers.mockReset();
    updateProvider.mockReset();
    createProvider.mockReset();
    deleteProvider.mockReset();
    fetchPublicSettings.mockReset();
    adminSettingsFetch.mockReset();
    showError.mockReset();
    showSuccess.mockReset();
    localeRef.value = "zh-CN";

    getSettings.mockResolvedValue({ ...baseSettingsResponse });
    updateSettings.mockImplementation(async (payload) => ({
      ...baseSettingsResponse,
      ...payload,
    }));
    getWebSearchEmulationConfig.mockResolvedValue({
      enabled: false,
      providers: [],
    });
    updateWebSearchEmulationConfig.mockResolvedValue({
      enabled: false,
      providers: [],
    });
    getAdminApiKey.mockResolvedValue({
      exists: false,
      masked_key: "",
    });
    getOverloadCooldownSettings.mockResolvedValue({
      enabled: true,
      cooldown_minutes: 10,
    });
    getRateLimit429CooldownSettings.mockResolvedValue({
      enabled: true,
      cooldown_seconds: 5,
    });
    updateRateLimit429CooldownSettings.mockImplementation(async (payload) => payload);
    getPanelRateLimitSettings.mockResolvedValue({
      enabled: false,
      user_rpm: 240,
      heavy_rpm: 60,
      exempt_admin: true,
      public_ip_rpm: 300,
    });
    updatePanelRateLimitSettings.mockImplementation(async (payload) => payload);
    getStreamTimeoutSettings.mockResolvedValue({
      enabled: true,
      action: "temp_unsched",
      temp_unsched_minutes: 5,
      threshold_count: 3,
      threshold_window_minutes: 10,
    });
    getRectifierSettings.mockResolvedValue({
      enabled: true,
      thinking_signature_enabled: true,
      thinking_budget_enabled: true,
      apikey_signature_enabled: false,
      apikey_signature_patterns: [],
    });
    getBetaPolicySettings.mockResolvedValue({
      rules: [],
    });
    getGroups.mockResolvedValue([]);
    listProxies.mockResolvedValue({
      items: [],
    });
    getProviders.mockResolvedValue({
      data: [],
    });
    getUserById.mockRejectedValue(new Error("not found"));
    listUsers.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 10 });
    fetchPublicSettings.mockResolvedValue(undefined);
    adminSettingsFetch.mockResolvedValue(undefined);
  });

  it("does not render legacy visible payment method controls", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openPaymentTab(wrapper);

    expect(wrapper.text()).not.toContain("可见方式");
    expect(wrapper.text()).not.toContain("支付来源");
  });

  it("links payment guidance to README sections instead of removed payment docs", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openPaymentTab(wrapper);

    const paymentLinks = wrapper
      .findAll("a")
      .filter((node) =>
        ["查看支付配置说明", "查看支持的支付方式"].includes(node.text()),
      );

    expect(paymentLinks).toHaveLength(2);
    expect(paymentLinks[0]?.attributes("href")).toBe(
      "https://github.com/Wei-Shaw/sub2api/blob/main/docs/PAYMENT_CN.md",
    );
    expect(paymentLinks[1]?.attributes("href")).toBe(
      "https://github.com/Wei-Shaw/sub2api/blob/main/docs/PAYMENT_CN.md#支持的支付方式",
    );
    for (const link of paymentLinks) {
      expect(link.attributes("href")).toContain("docs/PAYMENT");
    }
  });

  it("does not submit legacy visible payment method settings", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openPaymentTab(wrapper);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledTimes(1);
    const payload = updateSettings.mock.calls[0]?.[0];
    expect(payload).not.toHaveProperty("payment_visible_method_alipay_source");
    expect(payload).not.toHaveProperty("payment_visible_method_wxpay_source");
    expect(payload).not.toHaveProperty("payment_visible_method_alipay_enabled");
    expect(payload).not.toHaveProperty("payment_visible_method_wxpay_enabled");
  });

  it("submits Anthropic cache TTL injection gateway setting", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      enable_anthropic_cache_ttl_1h_injection: true,
    });

    const wrapper = mountView();

    await flushPromises();
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledTimes(1);
    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        enable_anthropic_cache_ttl_1h_injection: true,
      }),
    );
  });

  it("loads and saves the OpenAI Responses first-token metric mode", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      openai_ttft_mode: "visible",
    });

    const wrapper = mountView();

    await flushPromises();
    await openGatewayTab(wrapper);

    const modeSelect = wrapper.get('[data-testid="openai-ttft-mode"]');
    expect((modeSelect.element as HTMLSelectElement).value).toBe("visible");

    await modeSelect.setValue("semantic");
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    const payload = updateSettings.mock.calls.at(-1)?.[0] as Record<string, unknown>;
    expect(payload.openai_ttft_mode).toBe("semantic");
  });

  it.each([undefined, true])("loads and saves channel quota visibility independently (initial: %s)", async (initial) => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      channel_monitor_public_enabled: false,
      channel_monitor_show_quota: initial,
    });
    const wrapper = mountView();
    await flushPromises();
    try {
      const toggle = wrapper.get<HTMLInputElement>('input[aria-describedby="channel-monitor-show-quota-hint"]');
      expect(toggle.element.checked).toBe(initial ?? false);
      await toggle.setValue(!initial);
      await wrapper.find("form").trigger("submit.prevent");
      await flushPromises();
      expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
        channel_monitor_public_enabled: false,
        channel_monitor_show_quota: !initial,
      }));
      expect(toggle.element.checked).toBe(!initial);
      expect(fetchPublicSettings).toHaveBeenCalledWith(true);
    } finally {
      wrapper.unmount();
    }
  });

  it("loads, validates, and saves channel_monitor_health_minimum_sample", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      channel_monitor_health_minimum_sample: 25,
    });
    const wrapper = mountView();
    await flushPromises();
    try {
      const input = wrapper.get<HTMLInputElement>('[data-testid="channel-monitor-health-minimum-sample"]');
      expect(input.element.value).toBe("25");

      for (const invalid of ["0", "-1", "", "1001", "12.5"]) {
        await input.setValue(invalid);
        expect(wrapper.find('[data-testid="channel-monitor-health-minimum-sample-error"]').exists()).toBe(true);
        await wrapper.find("form").trigger("submit.prevent");
        await flushPromises();
        expect(updateSettings).not.toHaveBeenCalled();
        expect(showError).toHaveBeenCalled();
      }

      for (const valid of [1, 1000]) {
        showError.mockClear();
        updateSettings.mockClear();
        await input.setValue(String(valid));
        expect(wrapper.find('[data-testid="channel-monitor-health-minimum-sample-error"]').exists()).toBe(false);
        await wrapper.find("form").trigger("submit.prevent");
        await flushPromises();
        expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
          channel_monitor_health_minimum_sample: valid,
        }));
      }
    } finally {
      wrapper.unmount();
    }
  });

  it("saves channel_monitor_health_minimum_sample independently when public monitor is disabled", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      channel_monitor_public_enabled: false,
      channel_monitor_health_minimum_sample: 10,
    });
    const wrapper = mountView();
    await flushPromises();
    try {
      const input = wrapper.get<HTMLInputElement>('[data-testid="channel-monitor-health-minimum-sample"]');
      await input.setValue("15");
      await wrapper.find("form").trigger("submit.prevent");
      await flushPromises();
      expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
        channel_monitor_public_enabled: false,
        channel_monitor_health_minimum_sample: 15,
      }));
    } finally {
      wrapper.unmount();
    }
  });

  it("defaults channel_monitor_health_minimum_sample to 10 when absent from backend response", async () => {
    getSettings.mockResolvedValueOnce({ ...baseSettingsResponse });
    const wrapper = mountView();
    await flushPromises();
    try {
      const input = wrapper.get<HTMLInputElement>('[data-testid="channel-monitor-health-minimum-sample"]');
      expect(input.element.value).toBe("10");
    } finally {
      wrapper.unmount();
    }
  });

  it("loads and submits the dedicated Model Square feature switch", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      available_channels_enabled: false,
      model_square_enabled: true,
    });

    const wrapper = mountView();

    await flushPromises();
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledTimes(1);
    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        available_channels_enabled: false,
        model_square_enabled: true,
      }),
    );
  });

  it("loads and submits the Remote Compaction V2 rollback switch", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      openai_remote_compaction_v2_enabled: false,
    });

    const wrapper = mountView();

    await flushPromises();
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        openai_remote_compaction_v2_enabled: false,
      }),
    );
  });

  it("loads and submits the Group Usage Rollup rollback switch", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      group_usage_rollup_enabled: false,
    });

    const wrapper = mountView();

    await flushPromises();
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        group_usage_rollup_enabled: false,
      }),
    );
  });

  it("reloads the confirmed Group Usage Rollup value when a later save step fails", async () => {
    getSettings
      .mockResolvedValueOnce({
        ...baseSettingsResponse,
        group_usage_rollup_enabled: false,
      })
      .mockResolvedValueOnce({
        ...baseSettingsResponse,
        group_usage_rollup_enabled: true,
      });
    updateSettings.mockRejectedValueOnce(new Error("payment refresh failed"));
    const wrapper = mountView();

    await flushPromises();
    const card = wrapper.findAll(".card").find((node) =>
      node.text().includes("groupUsageRollup"),
    );
    expect(card).toBeDefined();
    await card?.find(".toggle-stub").setValue(true);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(getSettings).toHaveBeenCalledTimes(2);
    const refreshedCard = wrapper.findAll(".card").find((node) =>
      node.text().includes("groupUsageRollup"),
    );
    expect(refreshedCard?.find<HTMLInputElement>(".toggle-stub").element.checked).toBe(true);
  });

  it("restores the prior Group Usage Rollup value when save and reload both fail", async () => {
    getSettings
      .mockResolvedValueOnce({
        ...baseSettingsResponse,
        group_usage_rollup_enabled: false,
      })
      .mockRejectedValueOnce(new Error("settings reload failed"));
    updateSettings.mockRejectedValueOnce(new Error("payment refresh failed"));
    const wrapper = mountView();

    await flushPromises();
    const card = wrapper.findAll(".card").find((node) =>
      node.text().includes("groupUsageRollup"),
    );
    expect(card).toBeDefined();
    await card?.find(".toggle-stub").setValue(true);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(getSettings).toHaveBeenCalledTimes(2);
    const refreshedCard = wrapper.findAll(".card").find((node) =>
      node.text().includes("groupUsageRollup"),
    );
    expect(refreshedCard?.find<HTMLInputElement>(".toggle-stub").element.checked).toBe(false);
  });

  it("submits message cache_control rewrite and local response cache gateway settings", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      rewrite_message_cache_control: true,
      local_response_cache_enabled: true,
    });

    const wrapper = mountView();

    await flushPromises();
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledTimes(1);
    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        rewrite_message_cache_control: true,
        local_response_cache_enabled: true,
      }),
    );
  });

  it("does not render cache management content inside general settings", async () => {
    const wrapper = mountView();

    await flushPromises();

    expect(wrapper.text()).not.toContain("缓存使用情况");
    expect(wrapper.text()).not.toContain("tools_or_functions");
    expect(wrapper.text()).not.toContain("stream_incomplete");
  });

  it("loads and submits announcement translation settings without echoing the saved API key", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      announcement_translation_enabled: true,
      announcement_translation_base_url: "https://translation.example.com/v1",
      announcement_translation_api_key_configured: true,
      announcement_translation_model: "translation-model",
      announcement_translation_timeout_seconds: 75,
    });

    const wrapper = mountView();
    await flushPromises();

    expect(wrapper.text()).toContain("公告自动翻译");
    expect(
      wrapper.find('input[placeholder="https://api.openai.com/v1"]').element,
    ).toHaveProperty("value", "https://translation.example.com/v1");
    expect(
      wrapper.find('input[placeholder="gpt-4.1-mini"]').element,
    ).toHaveProperty("value", "translation-model");

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        announcement_translation_enabled: true,
        announcement_translation_base_url:
          "https://translation.example.com/v1",
        announcement_translation_model: "translation-model",
        announcement_translation_timeout_seconds: 75,
      }),
    );
    expect(
      updateSettings.mock.calls[0]?.[0].announcement_translation_api_key,
    ).toBeUndefined();
  });

  it("submits Antigravity user agent version gateway setting", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      antigravity_user_agent_version: "1.23.2",
    });

    const wrapper = mountView();

    await flushPromises();
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledTimes(1);
    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        antigravity_user_agent_version: "1.23.2",
      }),
    );
  });

  it("loads synced Codex version and submits only writable version settings", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      openai_codex_client_version: "0.150.0",
      openai_codex_client_version_synced: "0.151.0",
      openai_codex_version_auto_sync_enabled: false,
    });

    const wrapper = mountView();
    await flushPromises();

    expect(wrapper.text()).toContain(
      "admin.settings.gatewayForwarding.openaiCodexVersionSyncedValue",
    );
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        openai_codex_client_version: "0.150.0",
        openai_codex_version_auto_sync_enabled: false,
      }),
    );
    expect(
      updateSettings.mock.calls[0]?.[0].openai_codex_client_version_synced,
    ).toBeUndefined();
  });

  it("saves Grok mapping only after explicit form submission", async () => {
    getSettings.mockResolvedValueOnce({ ...baseSettingsResponse, grok_default_text_model: "grok-4.6" });
    const wrapper = mountView();
    await flushPromises();
    const toggle = wrapper.get<HTMLInputElement>("#grok-cross-client-model-map");
    expect(toggle.element.checked).toBe(false);
    await toggle.setValue(true);
    await wrapper.get("#grok-default-text-model").setValue(" grok-4.7 ");
    expect(updateSettings).not.toHaveBeenCalled();
    await wrapper.get("form").trigger("submit.prevent");
    await flushPromises();
    expect(updateSettings).toHaveBeenCalledTimes(1);
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
      grok_default_text_model: "grok-4.7",
      grok_cross_client_model_map_enabled: true,
    }));
    expect(toggle.element.checked).toBe(true);
    expect(wrapper.get<HTMLInputElement>("#grok-default-text-model").element.value).toBe("grok-4.7");
    await toggle.setValue(false);
    expect(updateSettings).toHaveBeenCalledTimes(1);
    await wrapper.get("form").trigger("submit.prevent");
    await flushPromises();
    expect(updateSettings).toHaveBeenCalledTimes(2);
    expect(updateSettings).toHaveBeenLastCalledWith(expect.objectContaining({
      grok_default_text_model: "grok-4.7",
      grok_cross_client_model_map_enabled: false,
    }));
    expect(toggle.element.checked).toBe(false);
    wrapper.unmount();
  });

  it("AC23: does not render the removed global x_search price control", async () => {
    const wrapper = mountView();
    try {
      await flushPromises();
      await openSecurityTab(wrapper);
      expect(wrapper.find("#settings-x-search-price").exists()).toBe(false);
      expect(wrapper.text()).not.toContain("admin.settings.registration.xSearchPrice");
    } finally {
      wrapper.unmount();
    }
  });

  it("manages balance low notification excluded users", async () => {
    vi.useFakeTimers();
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      balance_low_notify_enabled: true,
      balance_low_notify_excluded_user_ids: [7],
    });
    getUserById.mockResolvedValueOnce({
      id: 7,
      email: "blocked@example.com",
      username: "blocked",
      balance: 2,
      role: "user",
      status: "active",
      concurrency: 1,
      allowed_groups: null,
      balance_notify_enabled: true,
      balance_notify_threshold: null,
      balance_notify_extra_emails: [],
      created_at: "2026-01-01T00:00:00Z",
      updated_at: "2026-01-01T00:00:00Z",
      notes: "",
    });
    listUsers.mockResolvedValueOnce({
      items: [
        {
          id: 8,
          email: "candidate@example.com",
          username: "candidate",
          balance: 1.5,
          role: "user",
          status: "active",
          concurrency: 1,
          allowed_groups: null,
          balance_notify_enabled: true,
          balance_notify_threshold: null,
          balance_notify_extra_emails: [],
          created_at: "2026-01-01T00:00:00Z",
          updated_at: "2026-01-01T00:00:00Z",
          notes: "",
        },
      ],
      total: 1,
      page: 1,
      page_size: 10,
    });

    try {
      const wrapper = mountView();
      await flushPromises();
      await openEmailTab(wrapper);

      expect(getUserById).toHaveBeenCalledWith(7);
      expect(wrapper.text()).toContain("blocked@example.com");

      const searchInput = wrapper.find('input[placeholder="输入用户邮箱或用户名添加排除账号"]');
      await searchInput.setValue("candidate");
      vi.advanceTimersByTime(300);
      await flushPromises();
      expect(listUsers).toHaveBeenCalledWith(1, 10, {
        search: "candidate",
        sort_by: "id",
        sort_order: "asc",
      });

      const candidateButton = wrapper.findAll("button").find((node) => node.text().includes("candidate@example.com"));
      expect(candidateButton).toBeDefined();
      await candidateButton?.trigger("click");
      await flushPromises();
      expect(wrapper.text()).toContain("candidate@example.com");

      const blockedRow = wrapper.findAll("div").find((node) => node.text().includes("blocked@example.com"));
      const removeButton = blockedRow?.findAll("button").find((node) => node.text().includes("删除"));
      expect(removeButton).toBeDefined();
      await removeButton?.trigger("click");
      await wrapper.find("form").trigger("submit.prevent");
      await flushPromises();

      expect(updateSettings).toHaveBeenCalledWith(
        expect.objectContaining({
          balance_low_notify_excluded_user_ids: [8],
        }),
      );
    } finally {
      vi.useRealTimers();
    }
  });

  it("updates provider enablement immediately and reloads providers", async () => {
    const provider = {
      id: 7,
      provider_key: "alipay",
      name: "Official Alipay",
      config: {},
      supported_types: ["alipay"],
      enabled: false,
      payment_mode: "",
      refund_enabled: false,
      allow_user_refund: false,
      limits: "",
      sort_order: 0,
    };
    getProviders.mockReset();
    getProviders
      .mockResolvedValueOnce({ data: [provider] })
      .mockResolvedValueOnce({ data: [{ ...provider, enabled: true }] });
    updateProvider.mockResolvedValue({ data: { ...provider, enabled: true } });

    const PaymentProviderListStub = defineComponent({
      emits: ["toggleField"],
      setup(_, { emit }) {
        return () =>
          h(
            "button",
            {
              class: "provider-toggle-stub",
              onClick: () => emit("toggleField", provider, "enabled"),
            },
            "toggle provider",
          );
      },
    });

    const wrapper = mount(SettingsView, {
      global: {
        stubs: {
          AppLayout: AppLayoutStub,
          Select: SelectStub,
          Toggle: ToggleStub,
          Icon: true,
          ConfirmDialog: true,
          PaymentProviderList: PaymentProviderListStub,
          PaymentProviderDialog: true,
          GroupBadge: true,
          GroupOptionItem: true,
          ProxySelector: true,
          ImageUpload: ImageUploadStub,
          BackupSettings: true,
          AdminAccessKeysSettings: true,
          RegistrationEmailBlacklistEditor: true,
          TotpStepUpDialog: true,
        },
      },
    });

    await flushPromises();
    await openPaymentTab(wrapper);
    await wrapper.get(".provider-toggle-stub").trigger("click");
    await flushPromises();

    expect(updateProvider).toHaveBeenCalledWith(7, { enabled: true });
    expect(getProviders).toHaveBeenCalledTimes(2);
  });

  it('loads, saves and reloads usage thresholds with platform defaults', async () => {
    getSettings.mockResolvedValueOnce({ ...baseSettingsResponse, account_scheduling_thresholds: { openai: 90 } });
    const wrapper = mountView(); await flushPromises();
    expect((wrapper.get('#scheduling-threshold-openai').element as HTMLInputElement).value).toBe('90');
    expect((wrapper.get('#scheduling-threshold-anthropic').element as HTMLInputElement).value).toBe('100');
    await wrapper.get('#scheduling-threshold-openai').setValue('85');
    updateSettings.mockResolvedValueOnce({ ...baseSettingsResponse, account_scheduling_thresholds: { openai: 85, anthropic: 100, grok: 100 } });
    await wrapper.find('form').trigger('submit.prevent'); await flushPromises();
    expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({ account_scheduling_thresholds: { openai: 85, anthropic: 100, grok: 100 } }));
    expect((wrapper.get('#scheduling-threshold-openai').element as HTMLInputElement).value).toBe('85');
  });

  it('rejects invalid thresholds without an API write', async () => {
    const wrapper = mountView(); await flushPromises();
    await wrapper.get('#scheduling-threshold-openai').setValue('101');
    await wrapper.find('form').trigger('submit.prevent'); await flushPromises();
    expect(updateSettings).not.toHaveBeenCalled();
    expect(showError).toHaveBeenCalledWith('admin.settings.scheduling.thresholdInvalid');
  });

  it('exposes the OpenCode Go usage refresh settings entry inside SettingsView', async () => {
    const wrapper = mountView(); await flushPromises();
    const btn = wrapper.get('[data-testid="settings-opencode-go-usage-open"]');
    expect(btn.exists()).toBe(true);
    expect(btn.text()).toBe('admin.accounts.opencodeGo.settingsOpenButton');
  });

  it("renders advanced scheduler copy as local experimental gateway policy", async () => {
    const wrapper = mountView();

    await flushPromises();

    expect(wrapper.text()).toContain("OpenAI 实验调度策略");
    expect(wrapper.text()).toContain(
      "默认关闭。开启后仅影响本网关在 OpenAI 账号间的实验性调度选择逻辑",
    );
    expect(wrapper.text()).not.toContain("OpenAI 高级调度器");
  });

  it("passes translated upload and remove labels to the payment help image uploader", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openPaymentTab(wrapper);

    const imageUploads = wrapper.findAll(".image-upload-stub");
    expect(imageUploads.length).toBeGreaterThan(0);

    const paymentHelpImageUpload = imageUploads.find(
      (node) => node.attributes("data-placeholder") === "admin.settings.payment.helpImagePlaceholder",
    );

    expect(paymentHelpImageUpload).toBeDefined();
    expect(paymentHelpImageUpload?.attributes("data-upload-label")).toBe("上传图片");
    expect(paymentHelpImageUpload?.attributes("data-remove-label")).toBe("移除");
  });

  it("requires a reason before changing the sales pricing resolver state", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      sales_pricing_resolver_enabled: false,
    });

    const wrapper = mountView();
    await flushPromises();

    expect(wrapper.get('[data-testid="sales-pricing-current-status"]').text()).toContain(
      "admin.settings.features.salesPricingResolver.currentDisabled",
    );
    await wrapper.get('[data-testid="sales-pricing-resolver-toggle"]').setValue(true);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).not.toHaveBeenCalled();
    expect(showError).toHaveBeenCalledWith(
      "admin.settings.features.salesPricingResolver.reasonValidation",
    );
  });

  it("does not submit sales pricing fields when the state is unchanged", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      sales_pricing_resolver_enabled: false,
    });

    const wrapper = mountView();
    await flushPromises();

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    const payload = updateSettings.mock.calls.at(-1)?.[0];
    expect(payload).not.toHaveProperty("sales_pricing_resolver_enabled");
    expect(payload).not.toHaveProperty("sales_pricing_change_reason");
  });

  it("submits the trimmed reason when sales pricing state changes", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      sales_pricing_resolver_enabled: false,
    });

    const wrapper = mountView();
    await flushPromises();

    await wrapper.get('[data-testid="sales-pricing-resolver-toggle"]').setValue(true);
    await wrapper.get('[data-testid="sales-pricing-change-reason"]').setValue(
      "  恢复销售价格解析链路  ",
    );
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        sales_pricing_resolver_enabled: true,
        sales_pricing_change_reason: "恢复销售价格解析链路",
      }),
    );
  });

  it("keeps the attempted sales pricing state and reason after a save failure", async () => {
    getSettings.mockResolvedValue({
      ...baseSettingsResponse,
      sales_pricing_resolver_enabled: false,
    });
    updateSettings.mockRejectedValueOnce(new Error("save failed"));

    const wrapper = mountView();
    await flushPromises();

    const toggle = wrapper.get('[data-testid="sales-pricing-resolver-toggle"]');
    const reason = wrapper.get('[data-testid="sales-pricing-change-reason"]');
    await toggle.setValue(true);
    await reason.setValue("紧急恢复销售价格解析");
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect((toggle.element as HTMLInputElement).checked).toBe(true);
    expect((reason.element as HTMLTextAreaElement).value).toBe("紧急恢复销售价格解析");
    expect(showError).toHaveBeenCalledWith("error");
  });

  it("requires a reason before changing the OpenAI Team resolver state", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      openai_team_linked_resolver_enabled: false,
    });

    const wrapper = mountView();
    await flushPromises();

    expect(wrapper.get('[data-testid="openai-team-linked-current-status"]').text()).toContain(
      "admin.settings.features.openaiTeamLinkedResolver.currentDisabled",
    );
    await wrapper.get('[data-testid="openai-team-linked-resolver-toggle"]').setValue(true);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).not.toHaveBeenCalled();
    expect(showError).toHaveBeenCalledWith(
      "admin.settings.features.openaiTeamLinkedResolver.reasonValidation",
    );
  });

  it("submits the trimmed reason when the OpenAI Team resolver state changes", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      openai_team_linked_resolver_enabled: false,
    });

    const wrapper = mountView();
    await flushPromises();

    await wrapper.get('[data-testid="openai-team-linked-resolver-toggle"]').setValue(true);
    await wrapper.get('[data-testid="openai-team-linked-change-reason"]').setValue(
      "  恢复 Team 联动  ",
    );
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        openai_team_linked_resolver_enabled: true,
        openai_team_linked_change_reason: "恢复 Team 联动",
      }),
    );
  });
});

describe("admin SettingsView wechat connect controls", () => {
  beforeEach(() => {
    getSettings.mockReset();
    updateSettings.mockReset();
    getWebSearchEmulationConfig.mockReset();
    updateWebSearchEmulationConfig.mockReset();
    getAdminApiKey.mockReset();
    getOverloadCooldownSettings.mockReset();
    getRateLimit429CooldownSettings.mockReset();
    updateRateLimit429CooldownSettings.mockReset();
    getPanelRateLimitSettings.mockReset();
    updatePanelRateLimitSettings.mockReset();
    getStreamTimeoutSettings.mockReset();
    getRectifierSettings.mockReset();
    getBetaPolicySettings.mockReset();
    getGroups.mockReset();
    listProxies.mockReset();
    getProviders.mockReset();
    getUserById.mockReset();
    listUsers.mockReset();
    updateProvider.mockReset();
    createProvider.mockReset();
    deleteProvider.mockReset();
    fetchPublicSettings.mockReset();
    adminSettingsFetch.mockReset();
    showError.mockReset();
    showSuccess.mockReset();

    getSettings.mockResolvedValue({
      ...baseSettingsResponse,
      payment_visible_method_wxpay_source: "official_wxpay",
    });
    updateSettings.mockImplementation(async (payload) => ({
      ...baseSettingsResponse,
      payment_visible_method_wxpay_source: "official_wxpay",
      ...payload,
    }));
    getWebSearchEmulationConfig.mockResolvedValue({
      enabled: false,
      providers: [],
    });
    updateWebSearchEmulationConfig.mockResolvedValue({
      enabled: false,
      providers: [],
    });
    getAdminApiKey.mockResolvedValue({
      exists: false,
      masked_key: "",
    });
    getOverloadCooldownSettings.mockResolvedValue({
      enabled: true,
      cooldown_minutes: 10,
    });
    getRateLimit429CooldownSettings.mockResolvedValue({
      enabled: true,
      cooldown_seconds: 5,
    });
    updateRateLimit429CooldownSettings.mockImplementation(async (payload) => payload);
    getPanelRateLimitSettings.mockResolvedValue({
      enabled: false,
      user_rpm: 240,
      heavy_rpm: 60,
      exempt_admin: true,
      public_ip_rpm: 300,
    });
    updatePanelRateLimitSettings.mockImplementation(async (payload) => payload);
    getStreamTimeoutSettings.mockResolvedValue({
      enabled: true,
      action: "temp_unsched",
      temp_unsched_minutes: 5,
      threshold_count: 3,
      threshold_window_minutes: 10,
    });
    getRectifierSettings.mockResolvedValue({
      enabled: true,
      thinking_signature_enabled: true,
      thinking_budget_enabled: true,
      apikey_signature_enabled: false,
      apikey_signature_patterns: [],
    });
    getBetaPolicySettings.mockResolvedValue({
      rules: [],
    });
    getGroups.mockResolvedValue([]);
    listProxies.mockResolvedValue({
      items: [],
    });
    getProviders.mockResolvedValue({
      data: [],
    });
    getUserById.mockRejectedValue(new Error("not found"));
    listUsers.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 10 });
    fetchPublicSettings.mockResolvedValue(undefined);
    adminSettingsFetch.mockResolvedValue(undefined);
  });

  it("loads and echoes WeChat Connect fields from the backend payload", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openSecurityTab(wrapper);

    expect(
      (
        wrapper.get('[data-testid="wechat-connect-mp-app-id"]')
          .element as HTMLInputElement
      ).value,
    ).toBe("wx-app-id-123");
    expect(
      (
        wrapper.get('[data-testid="wechat-connect-open-enabled"]')
          .element as HTMLInputElement
      ).checked,
    ).toBe(false);
    expect(
      (
        wrapper.get('[data-testid="wechat-connect-mp-enabled"]')
          .element as HTMLInputElement
      ).checked,
    ).toBe(true);
    expect(wrapper.find('[data-testid="wechat-connect-scopes"]').exists()).toBe(
      false,
    );
    expect(
      wrapper
        .get('[data-testid="wechat-connect-mp-app-secret"]')
        .attributes("placeholder"),
    ).toContain("密钥已配置");
    expect(
      (
        wrapper.get('[data-testid="wechat-connect-frontend-redirect-url"]')
          .element as HTMLInputElement
      ).value,
    ).toBe("/auth/wechat/callback");
  });

  it("links GitHub OAuth Apps guide to GitHub developer settings", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      github_oauth_enabled: true,
    });

    const wrapper = mountView();

    await flushPromises();
    await openSecurityTab(wrapper);

    const link = wrapper.get('[data-testid="github-oauth-apps-guide-link"]');
    expect(link.text()).toContain("OAuth Apps");
    expect(link.attributes("href")).toBe("https://github.com/settings/developers");
    expect(link.attributes("target")).toBe("_blank");
    expect(link.attributes("rel")).toContain("noopener");
  });

  it("saves WeChat Connect fields using the backend contract and clears the secret after save", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openSecurityTab(wrapper);

    await wrapper
      .get('[data-testid="wechat-connect-mp-app-id"]')
      .setValue("wx-app-id-updated");
    await wrapper
      .get('[data-testid="wechat-connect-mp-app-secret"]')
      .setValue("new-secret");
    await wrapper
      .get('[data-testid="wechat-connect-open-enabled"]')
      .setValue(true);
    await wrapper
      .get('[data-testid="wechat-connect-mp-enabled"]')
      .setValue(true);
    await wrapper
      .get('[data-testid="wechat-connect-redirect-url"]')
      .setValue("https://admin.example.com/api/v1/auth/oauth/wechat/callback");
    await wrapper
      .get('[data-testid="wechat-connect-frontend-redirect-url"]')
      .setValue("/auth/wechat/callback");
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledTimes(1);
    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        wechat_connect_enabled: true,
        wechat_connect_app_id: "wx-app-id-updated",
        wechat_connect_open_enabled: true,
        wechat_connect_mp_enabled: true,
        wechat_connect_mp_app_id: "wx-app-id-updated",
        wechat_connect_mp_app_secret: "new-secret",
        wechat_connect_redirect_url:
          "https://admin.example.com/api/v1/auth/oauth/wechat/callback",
        wechat_connect_frontend_redirect_url: "/auth/wechat/callback",
      }),
    );
    expect(
      (
        wrapper.get('[data-testid="wechat-connect-mp-app-secret"]')
          .element as HTMLInputElement
      ).value,
    ).toBe("");
    expect(
      wrapper
        .get('[data-testid="wechat-connect-mp-app-secret"]')
        .attributes("placeholder"),
    ).toContain("密钥已配置");
  });

  it("collapses auth source defaults until the source is enabled", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openUsersTab(wrapper);

    expect(
      (
        wrapper.get('[data-testid="auth-source-email-enabled"]')
          .element as HTMLInputElement
      ).checked,
    ).toBe(false);
    expect(
      wrapper.find('[data-testid="auth-source-email-panel"]').exists(),
    ).toBe(false);
    expect(wrapper.text()).not.toContain("注册即授权");

    await wrapper
      .get('[data-testid="auth-source-email-enabled"]')
      .setValue(true);

    expect(
      wrapper.find('[data-testid="auth-source-email-panel"]').exists(),
    ).toBe(true);
    expect(wrapper.text()).toContain("首次绑定时授权");
  });

  it("preserves optional OIDC compatibility flags instead of forcing them on save", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      oidc_connect_enabled: true,
      oidc_connect_use_pkce: false,
      oidc_connect_validate_id_token: false,
    });

    const wrapper = mountView();

    await flushPromises();
    await openSecurityTab(wrapper);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledTimes(1);
    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        oidc_connect_use_pkce: false,
        oidc_connect_validate_id_token: false,
      }),
    );
  });
});

describe("admin SettingsView platform quota matrix", () => {
  beforeEach(() => {
    getSettings.mockReset();
    updateSettings.mockReset();
    getWebSearchEmulationConfig.mockReset();
    updateWebSearchEmulationConfig.mockReset();
    getAdminApiKey.mockReset();
    getOverloadCooldownSettings.mockReset();
    getRateLimit429CooldownSettings.mockReset();
    updateRateLimit429CooldownSettings.mockReset();
    getPanelRateLimitSettings.mockReset();
    updatePanelRateLimitSettings.mockReset();
    getStreamTimeoutSettings.mockReset();
    getRectifierSettings.mockReset();
    getBetaPolicySettings.mockReset();
    getGroups.mockReset();
    listProxies.mockReset();
    getProviders.mockReset();
    updateProvider.mockReset();
    createProvider.mockReset();
    deleteProvider.mockReset();
    fetchPublicSettings.mockReset();
    adminSettingsFetch.mockReset();
    showError.mockReset();
    showSuccess.mockReset();
    localeRef.value = "zh-CN";

    getSettings.mockResolvedValue({ ...baseSettingsResponse });
    updateSettings.mockImplementation(async (payload) => ({
      ...baseSettingsResponse,
      ...payload,
    }));
    getWebSearchEmulationConfig.mockResolvedValue({ enabled: false, providers: [] });
    updateWebSearchEmulationConfig.mockResolvedValue({ enabled: false, providers: [] });
    getAdminApiKey.mockResolvedValue({ exists: false, masked_key: "" });
    getOverloadCooldownSettings.mockResolvedValue({});
    getRateLimit429CooldownSettings.mockResolvedValue({});
    updateRateLimit429CooldownSettings.mockResolvedValue({});
    getPanelRateLimitSettings.mockResolvedValue({
      enabled: false,
      user_rpm: 240,
      heavy_rpm: 60,
      exempt_admin: true,
      public_ip_rpm: 300,
    });
    updatePanelRateLimitSettings.mockImplementation(async (payload) => payload);
    getStreamTimeoutSettings.mockResolvedValue({});
    getRectifierSettings.mockResolvedValue({});
    getBetaPolicySettings.mockResolvedValue({});
    getGroups.mockResolvedValue([]);
    listProxies.mockResolvedValue({ items: [] });
    getProviders.mockResolvedValue({ data: [] });
  });

  it.each(
    ["email", "linuxdo", "oidc", "wechat"].flatMap(source =>
      ["en", "zh"].map(locale => ({ source, locale })),
    ),
  )("AC09: follows catalog order and keeps quota platform IDs for $source ($locale)", async ({ source, locale }) => {
    const id = "ac09_quota_fixture";
    const name = "Catalog Quota Fixture";
    const windows = { daily: 0, weekly: null, monthly: 31 };
    setPlatformCatalog({ platforms: [{
      id, display_name: name, gateway: "none", cn_provider: false,
      group_platform: true, quota_platform: true,
    }, ...BUILTIN_PLATFORM_CATALOG.platforms] });
    useRealI18n.enabled = true;
    const i18n = createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false });
    const sourceQuotaKey = `auth_source_default_${source}_platform_quotas`;
    const orderedQuotas = BUILTIN_PLATFORM_CATALOG.platforms
      .filter(platform => platform.quota_platform)
      .map((platform, index) => [platform.id, { daily: null, weekly: null, monthly: 100 + index }] as const);
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      default_platform_quotas: { ...baseSettingsResponse.default_platform_quotas, [id]: windows },
      [`auth_source_default_${source}_grant_on_signup`]: true,
      [sourceQuotaKey]: Object.fromEntries([[id, windows], ...orderedQuotas].reverse()),
    });
    const wrapper = mountView(i18n);
    try {
      await flushPromises();
      const usersLabel = i18n.global.t("admin.settings.tabs.users");
      expect(i18n.global.te(`admin.groups.platforms.${id}`)).toBe(false);
      await wrapper.findAll('button[role="tab"]').find(button => button.text() === usersLabel)!.trigger("click");
      const globalTable = wrapper.findAll("table").find(table =>
        table.find("th").exists() && table.get("th").text() === i18n.global.t("admin.settings.platformQuota.platform"))!;
      const sourceTable = wrapper.get(`[data-testid="auth-source-${source}-panel"] table`);
      const inputs = (row: ReturnType<typeof wrapper.get>) => row.findAll<HTMLInputElement>('input[type="number"]');
      expect(sourceTable.findAll("tbody tr").map(row => inputs(row)[2].element.value)).toEqual(
        ["31", ...orderedQuotas.map(([, quota]) => String(quota.monthly))],
      );
      // Locate by the fixture's loaded value so the test can diagnose a wrong label.
      const fixtureRow = (table: ReturnType<typeof wrapper.get>) =>
        table.findAll("tbody tr").find(row => inputs(row)[2]?.element.value === "31")!;
      const sourceRow = fixtureRow(sourceTable);
      for (const [scope, row] of [["system defaults", fixtureRow(globalTable)], [`${source} defaults`, sourceRow]] as const) {
        expect.soft(row.get("td").text(), scope).toContain(name);
        expect(inputs(row).map(input => input.element.value)).toEqual(["0", "", "31"]);
      }
      await inputs(sourceRow)[1].setValue("7.5");
      await wrapper.get("form").trigger("submit");
      await flushPromises();
      expect(updateSettings).toHaveBeenCalledTimes(1);
      expect(updateSettings).toHaveBeenCalledWith(expect.objectContaining({
        default_platform_quotas: expect.objectContaining({ [id]: windows }),
        [sourceQuotaKey]: expect.objectContaining({
          [id]: { ...windows, weekly: 7.5 },
        }),
      }));
    } finally {
      wrapper.unmount();
      useRealI18n.enabled = false;
      resetPlatformCatalog();
    }
  });

  it("从 baseSettings 加载默认平台配额数据并在 Users tab 渲染全平台行", async () => {
    const wrapper = mountView();
    await flushPromises();
    await openUsersTab(wrapper);

    expect(getSettings).toHaveBeenCalled();

    const table = wrapper.findAll("table").find(table =>
      table.find("tbody td").exists() && table.get("tbody td").text() === "Anthropic");
    expect(table?.findAll("tbody tr").map(row => row.get("td").text())).toEqual(
      BUILTIN_PLATFORM_CATALOG.platforms.filter(platform => platform.quota_platform).map(platform => platform.display_name),
    );
  });

  it("AC09: 系统默认额度表按清单顺序渲染合成平台 P，并排除未登记历史平台", async () => {
    const id = "ac09_order_fixture";
    const name = "Catalog Order Fixture";
    const windows = { daily: 0, weekly: null, monthly: 31 };
    const quotaPlatforms = BUILTIN_PLATFORM_CATALOG.platforms.filter(platform => platform.quota_platform);
    setPlatformCatalog({ platforms: [{
      id, display_name: name, gateway: "none", cn_provider: false,
      group_platform: true, quota_platform: true,
    }, ...BUILTIN_PLATFORM_CATALOG.platforms] });
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      default_platform_quotas: {
        ...baseSettingsResponse.default_platform_quotas,
        [id]: windows,
        retired_unregistered_platform: { daily: 1, weekly: null, monthly: null },
      },
    });
    try {
      const wrapper = mountView();
      await flushPromises();
      await openUsersTab(wrapper);
      const table = wrapper.findAll("table").find(table =>
        table.find("tbody td").exists() && table.get("tbody td").text() === name);
      expect(table?.findAll("tbody tr").map(row => row.get("td").text())).toEqual(
        [name, ...quotaPlatforms.map(platform => platform.display_name)],
      );
      expect(wrapper.text()).not.toContain("retired_unregistered_platform");
    } finally {
      resetPlatformCatalog();
    }
  });

  it("保存时 updateSettings payload 应包含嵌套 default_platform_quotas 对象（含全平台）", async () => {
    const wrapper = mountView();
    await flushPromises();
    await openUsersTab(wrapper);

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalled();
    const lastCallArgs = updateSettings.mock.calls.at(-1);
    expect(lastCallArgs).toBeDefined();
    const payload = lastCallArgs![0] as Record<string, unknown>;

    // 应携带嵌套对象，而非扁平字段
    expect(payload).toHaveProperty("default_platform_quotas");
    const quotas = payload["default_platform_quotas"] as Record<string, unknown>;
    const platforms = ["anthropic", "openai", "gemini", "antigravity", "grok", "seedace", "kimi", "zhipu", "deepseek"];
    for (const p of platforms) {
      expect(quotas).toHaveProperty(p);
      const pq = quotas[p] as Record<string, unknown>;
      expect(pq).toHaveProperty("daily");
      expect(pq).toHaveProperty("weekly");
      expect(pq).toHaveProperty("monthly");
    }

    // 不应存在旧扁平字段
    expect(payload).not.toHaveProperty("default_platform_quota_anthropic_daily");
    expect(payload).not.toHaveProperty("default_platform_quota_openai_weekly");
  });

  it("加载后 form.default_platform_quotas 含全平台，从嵌套 JSON 正确读取数值", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      default_platform_quotas: {
        anthropic: { daily: 5, weekly: null, monthly: null },
        openai:    { daily: null, weekly: 12.5, monthly: null },
        // gemini / antigravity 缺失 → 应被归一化为全 null
      },
    });

    const wrapper = mountView();
    await flushPromises();
    await openUsersTab(wrapper);

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    const payload = updateSettings.mock.calls.at(-1)![0] as Record<string, unknown>;
    const quotas = payload["default_platform_quotas"] as Record<string, Record<string, unknown>>;

    expect(quotas["anthropic"]?.["daily"]).toBe(5);
    expect(quotas["openai"]?.["weekly"]).toBe(12.5);
    // 缺失平台应补全为 null
    expect(quotas["gemini"]).toEqual({ daily: null, weekly: null, monthly: null });
    expect(quotas["antigravity"]).toEqual({ daily: null, weekly: null, monthly: null });
  });

  it("空输入（v-model.number 产出 \"\"）在提交时清洗为 null 而非空字符串", async () => {
    // 模拟后端返回带有 anthropic daily 值的配额
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      default_platform_quotas: {
        anthropic: { daily: 10, weekly: null, monthly: null },
        openai:    { daily: null, weekly: null, monthly: null },
        gemini:    { daily: null, weekly: null, monthly: null },
        antigravity: { daily: null, weekly: null, monthly: null },
      },
    });

    const wrapper = mountView();
    await flushPromises();
    await openUsersTab(wrapper);

    // 找到 anthropic daily 输入框并清空（模拟用户删除值）
    const inputs = wrapper.findAll('input[type="number"]');
    const anthropicDailyInput = inputs.find((i) => {
      const parent = i.element.closest("tr");
      return parent?.querySelector("td")?.textContent?.trim() === "Anthropic";
    });

    expect(anthropicDailyInput).toBeDefined();
    await anthropicDailyInput!.setValue("");

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    const payload = updateSettings.mock.calls.at(-1)![0] as Record<string, unknown>;
    const quotas = payload["default_platform_quotas"] as Record<string, Record<string, unknown>>;
    // 不管输入是什么，提交值应为 null（而非 "" 或 NaN）
    expect(quotas["anthropic"]?.["daily"]).toBe(null);
  });

  it("exposes the OpenAI Fast rule summary with an accessible name from its rule header", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      openai_fast_policy_settings: {
        rules: [
          {
            service_tier: "priority",
            action: "block",
            scope: "all",
            user_ids: [42],
            model_whitelist: ["gpt-5"],
            fallback_action: "pass",
          },
        ],
      },
    });

    const wrapper = mountView();
    await flushPromises();

    const title = wrapper.find("#openai-fast-rule-title-0");
    const summary = wrapper.find("#openai-fast-rule-summary-0");
    expect(title.exists()).toBe(true);
    expect(summary.exists()).toBe(true);
    expect(summary.attributes("aria-labelledby")).toBe("openai-fast-rule-title-0");
    expect(summary.attributes("role")).toBe("region");
    expect(summary.text().length).toBeGreaterThan(0);
  });

  it("summarizes a target rule with its fallback and a blank-target rule as all models", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      openai_fast_policy_settings: {
        rules: [
          {
            service_tier: "all",
            action: "filter",
            scope: "all",
            model_whitelist: ["gpt-5.6-sol"],
            fallback_action: "pass",
          },
          {
            service_tier: "all",
            action: "block",
            scope: "all",
            model_whitelist: ["   "],
          },
        ],
      },
    });

    const wrapper = mountView();
    await flushPromises();

    const targetSummary = wrapper.find("#openai-fast-rule-summary-0").text();
    expect(targetSummary).toContain("目标模型");
    expect(targetSummary).toContain("过滤");
    expect(targetSummary).toContain("其他模型");
    expect(targetSummary).toContain("透传");

    const blankSummary = wrapper.find("#openai-fast-rule-summary-1").text();
    expect(blankSummary).toContain("全部模型");
    expect(blankSummary).not.toContain("其他模型");
  });

  it("loads, edits, validates, and saves forwarded client-IP headers", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      api_key_acl_trust_forwarded_ip: false,
      forwarded_client_ip_headers: ["cf-connecting-ip", "X-Real-IP"],
    });
    const wrapper = mountView();
    await flushPromises();
    await openSecurityTab(wrapper);

    const card = wrapper.findAll(".card").find((node) =>
      node.text().includes("admin.settings.apiKeyAcl.title"),
    );
    expect(card).toBeDefined();
    const toggle = card!.get('input[type="checkbox"]');
    expect((toggle.element as HTMLInputElement).checked).toBe(false);
    expect(
      card!.find('[data-testid="forwarded-client-ip-headers-input"]').exists(),
    ).toBe(false);

    await toggle.setValue(true);
    expect(
      card!.findAll('[data-testid="forwarded-client-ip-header-tag"]'),
    ).toHaveLength(2);
    expect(card!.text()).toContain("Cf-Connecting-Ip");
    expect(card!.text()).toContain("X-Real-Ip");
    showError.mockClear();

    const input = card!.get('[data-testid="forwarded-client-ip-headers-input"]');
    await input.setValue("x-client-ip");
    await input.trigger("keydown", { key: "Enter", isComposing: true });
    expect(
      card!.findAll('[data-testid="forwarded-client-ip-header-tag"]'),
    ).toHaveLength(2);

    await input.trigger("keydown", { key: "Enter" });
    await input.setValue("X-CLIENT-IP");
    await input.trigger("keydown", { key: "Enter" });
    await input.setValue("invalid header");
    await input.trigger("keydown", { key: "Enter" });
    expect(showError).toHaveBeenCalledTimes(1);
    expect(
      card!.findAll('[data-testid="forwarded-client-ip-header-tag"]'),
    ).toHaveLength(3);

    const realIpTag = card!
      .findAll('[data-testid="forwarded-client-ip-header-tag"]')
      .find((tag) => tag.text().includes("X-Real-Ip"));
    expect(realIpTag).toBeDefined();
    await realIpTag!.get("button").trigger("click");
    expect(card!.text()).not.toContain("X-Real-Ip");

    await toggle.setValue(false);
    expect(
      card!.find('[data-testid="forwarded-client-ip-headers-input"]').exists(),
    ).toBe(false);
    await toggle.setValue(true);
    expect(card!.text()).toContain("X-Client-Ip");

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        api_key_acl_trust_forwarded_ip: true,
        forwarded_client_ip_headers: ["Cf-Connecting-Ip", "X-Client-Ip"],
      }),
    );
  });

  it("switches captcha provider to Aliyun and saves configuration", async () => {
    const wrapper = mountView();
    await flushPromises();
    await openSecurityTab(wrapper);

    const masterToggle = wrapper.get('[data-testid="captcha-enabled-toggle"]');
    await masterToggle.setValue(true);

    await wrapper.get('[data-testid="captcha-provider-aliyun"]').trigger("click");
    await flushPromises();

    const card = wrapper
      .findAll(".card")
      .find((node) => node.text().includes("admin.settings.captcha.title"));
    expect(card).toBeDefined();
    expect(card!.text()).toContain("admin.settings.aliyunCaptcha.region");
    expect(card!.text()).not.toContain("admin.settings.turnstile.siteKey");

    const inputs = card!
      .findAll("input")
      .filter((input) => input.attributes("type") !== "checkbox");
    await inputs[0]!.setValue("prefix-1");
    await inputs[1]!.setValue("scene-1");
    await inputs[2]!.setValue("ak-id");
    await inputs[3]!.setValue("ak-secret-value");

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        turnstile_enabled: false,
        tencent_captcha_enabled: false,
        aliyun_captcha_enabled: true,
        aliyun_captcha_prefix: "prefix-1",
        aliyun_captcha_scene_id: "scene-1",
        aliyun_captcha_access_key_id: "ak-id",
        aliyun_captcha_access_key_secret: "ak-secret-value",
        aliyun_captcha_region: "cn",
      }),
    );
  });

  it("switches captcha provider to Tencent and disables other providers", async () => {
    const wrapper = mountView();
    await flushPromises();
    await openSecurityTab(wrapper);

    const masterToggle = wrapper.get('[data-testid="captcha-enabled-toggle"]');
    await masterToggle.setValue(true);
    expect(wrapper.text()).toContain("admin.settings.turnstile.siteKey");

    await wrapper.get('[data-testid="captcha-provider-tencent"]').trigger("click");
    await flushPromises();

    const card = wrapper
      .findAll(".card")
      .find((node) => node.text().includes("admin.settings.captcha.title"));
    expect(card).toBeDefined();
    expect(card!.text()).not.toContain("admin.settings.turnstile.siteKey");

    const inputs = card!
      .findAll("input")
      .filter((input) => input.attributes("type") !== "checkbox");
    await inputs[0]!.setValue("123456789");
    await inputs[1]!.setValue("app-secret-value");
    await inputs[2]!.setValue("cloud-secret-id-value");
    await inputs[3]!.setValue("cloud-secret-key-value");

    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        turnstile_enabled: false,
        tencent_captcha_enabled: true,
        aliyun_captcha_enabled: false,
        tencent_captcha_app_id: "123456789",
        tencent_captcha_app_secret_key: "app-secret-value",
        tencent_captcha_cloud_secret_id: "cloud-secret-id-value",
        tencent_captcha_cloud_secret_key: "cloud-secret-key-value",
      }),
    );
  });

  it("turns off all captcha providers when master toggle is disabled", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      tencent_captcha_enabled: true,
      tencent_captcha_app_id: "123456789",
      tencent_captcha_app_secret_key_configured: true,
      tencent_captcha_cloud_secret_id_configured: true,
      tencent_captcha_cloud_secret_key_configured: true,
    });
    const wrapper = mountView();
    await flushPromises();
    await openSecurityTab(wrapper);

    const masterToggle = wrapper.get('[data-testid="captcha-enabled-toggle"]');
    expect((masterToggle.element as HTMLInputElement).checked).toBe(true);
    expect(wrapper.text()).toContain("admin.settings.tencentCaptcha.appId");

    await masterToggle.setValue(false);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        turnstile_enabled: false,
        tencent_captcha_enabled: false,
        aliyun_captcha_enabled: false,
      }),
    );
  });

  it("shows valid passkey RP configuration and persists the sign-in toggle", async () => {
    const wrapper = mountView();

    await flushPromises();
    await openSecurityTab(wrapper);

    const settings = wrapper.get('[data-testid="passkey-settings"]');
    const toggle = settings.get('[data-testid="passkey-toggle"]');
    expect(toggle.attributes("disabled")).toBeUndefined();
    expect(settings.text()).toContain("sub3.nebula-spaces.com");
    expect(settings.text()).toContain("https://sub3.nebula-spaces.com");
    expect(settings.text()).not.toContain("webauthn.enabled");

    await toggle.setValue(false);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({ passkey_enabled: false }),
    );
  });

  it("disables passkey sign-in when the RP configuration is unavailable", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      passkey_enabled: false,
      passkey_configured: false,
      passkey_rp_id: "",
      passkey_rp_origins: [],
    });
    const wrapper = mountView();

    await flushPromises();
    await openSecurityTab(wrapper);

    const settings = wrapper.get('[data-testid="passkey-settings"]');
    expect(settings.get('[data-testid="passkey-toggle"]').attributes("disabled")).toBeDefined();
    const status = settings.get('[data-testid="passkey-config-status"]');
    expect(status.text()).toContain(
      "admin.settings.security.passkeyNotConfigured",
    );
    expect(status.text()).toContain("webauthn.enabled");
    expect(status.text()).toContain("webauthn.rp_id");
    expect(status.text()).toContain("webauthn.rp_origins");
    expect(status.text()).toContain("然后重启服务");
  });

  it("falls back audit_log_retention_days to 180 when cleared while preserving explicit 0", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      audit_log_retention_days: 90,
    });
    const wrapper = mountView();

    await flushPromises();
    await openSecurityTab(wrapper);

    const retentionInput = wrapper.get("#audit-log-retention-days");
    expect((retentionInput.element as HTMLInputElement).value).toBe("90");

    // Clearing the numeric input yields "" via v-model.number; payload must fall back to 180.
    await retentionInput.setValue("");
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();
    expect(updateSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ audit_log_retention_days: 180 }),
    );

    // Explicit 0 must be preserved (permanent retention).
    await retentionInput.setValue("0");
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();
    expect(updateSettings).toHaveBeenLastCalledWith(
      expect.objectContaining({ audit_log_retention_days: 0 }),
    );
  });

  it("renders panel rate limit card and saves settings", async () => {
    getPanelRateLimitSettings.mockResolvedValue({
      enabled: true,
      user_rpm: 240,
      heavy_rpm: 60,
      exempt_admin: true,
      public_ip_rpm: 300,
    });
    updatePanelRateLimitSettings.mockImplementation(async (payload) => payload);

    const wrapper = mountView();
    await flushPromises();
    await openSecurityTab(wrapper);

    expect(getPanelRateLimitSettings).toHaveBeenCalled();
    expect(wrapper.text()).toContain("admin.settings.panelRateLimit.title");
    expect(wrapper.text()).toContain("admin.settings.panelRateLimit.proxySafeNote");

    const userRpmInput = wrapper.find('[data-testid="panel-rate-limit-user-rpm"]');
    expect(userRpmInput.exists()).toBe(true);
    await userRpmInput.setValue("120");

    const saveButton = wrapper.find('[data-testid="panel-rate-limit-save"]');
    expect(saveButton.exists()).toBe(true);
    await saveButton.trigger("click");
    await flushPromises();

    expect(updatePanelRateLimitSettings).toHaveBeenCalledWith({
      enabled: true,
      user_rpm: 120,
      heavy_rpm: 60,
      exempt_admin: true,
      public_ip_rpm: 300,
    });
    expect(showSuccess).toHaveBeenCalled();
  });

  it("renders a sticky bottom save bar outside the backup tab, hides compact_home_enabled UI, and preserves its value", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      compact_home_enabled: true,
      allow_user_view_error_requests: true,
      usage_ip_geo_enabled: true,
      custom_menu_items: [
        {
          id: "docs",
          label: "Docs",
          icon_svg: "",
          url: "https://docs.example.com",
          visibility: "user",
          sort_order: 0,
          hide_open_button: true,
        },
      ],
    });

    const wrapper = mountView();
    await flushPromises();

    const saveBar = wrapper.find('[data-testid="settings-sticky-save-bar"]');
    expect(saveBar.exists()).toBe(true);
    expect(saveBar.classes()).toContain("sticky");
    expect(saveBar.classes()).toContain("bottom-4");

    expect(wrapper.find('[data-testid="toggle-compact-home"]').exists()).toBe(false);
    const errorReqToggle = wrapper.find<HTMLInputElement>('[data-testid="toggle-allow-user-view-error-requests"]');
    const ipGeoToggle = wrapper.find<HTMLInputElement>('[data-testid="toggle-usage-ip-geo-enabled"]');
    const hideOpenCheckbox = wrapper.find<HTMLInputElement>('[data-testid="custom-menu-hide-open-button-0"]');

    expect(errorReqToggle.element.checked).toBe(true);
    expect(ipGeoToggle.element.checked).toBe(true);
    expect(hideOpenCheckbox.element.checked).toBe(true);

    await errorReqToggle.setValue(false);
    await ipGeoToggle.setValue(true);
    await hideOpenCheckbox.setValue(false);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        compact_home_enabled: true,
        allow_user_view_error_requests: false,
        usage_ip_geo_enabled: true,
        custom_menu_items: [
          expect.objectContaining({
            id: "docs",
            hide_open_button: false,
          }),
        ],
      }),
    );
  });

  it("keeps the sticky save bar hidden on the backup tab and defaults V10 switches off", async () => {
    getSettings.mockResolvedValueOnce({ ...baseSettingsResponse });
    const wrapper = mountView();
    await flushPromises();

    expect(wrapper.find('[data-testid="toggle-compact-home"]').exists()).toBe(false);
    expect(wrapper.find<HTMLInputElement>('[data-testid="toggle-allow-user-view-error-requests"]').element.checked).toBe(false);
    expect(wrapper.find<HTMLInputElement>('[data-testid="toggle-usage-ip-geo-enabled"]').element.checked).toBe(false);

    const backupTab = wrapper.find("#settings-tab-backup");
    await backupTab.trigger("click");
    await flushPromises();

    const saveBar = wrapper.find('[data-testid="settings-sticky-save-bar"]');
    expect(saveBar.attributes("style")).toContain("display: none");
  });

  it("defaults payment quick amounts to [10,50,100,500] and custom amount to false, supporting add/dedup/sort/remove/reset", async () => {
    getSettings.mockResolvedValueOnce({ ...baseSettingsResponse });
    const wrapper = mountView();
    await flushPromises();

    await wrapper.find("#settings-tab-payment").trigger("click");
    await flushPromises();

    const customToggle = wrapper.find<HTMLInputElement>('[data-testid="toggle-payment-custom-amount-enabled"]');
    expect(customToggle.element.checked).toBe(false);
    expect(wrapper.findAll('[data-testid^="quick-amount-chip-"]').map((el) => el.text().trim())).toEqual([
      "10",
      "50",
      "100",
      "500",
    ]);

    const input = wrapper.find<HTMLInputElement>('[data-testid="quick-amount-input"]');
    const addBtn = wrapper.find('[data-testid="quick-amount-add-btn"]');

    // Invalid inputs rejected
    await input.setValue("12.345");
    await addBtn.trigger("click");
    expect(wrapper.find('[data-testid="quick-amount-error"]').text()).toBe(
      "admin.settings.payment.quickAmountInvalid",
    );
    await input.setValue("0");
    await addBtn.trigger("click");
    expect(wrapper.find('[data-testid="quick-amount-error"]').exists()).toBe(true);

    // Valid unsorted + duplicate values get deduped and sorted ascending
    await input.setValue("25.5");
    await addBtn.trigger("click");
    await input.setValue("50.00");
    await addBtn.trigger("click");
    expect(wrapper.findAll('[data-testid^="quick-amount-chip-"]').map((el) => el.text().trim())).toEqual([
      "10",
      "25.5",
      "50",
      "100",
      "500",
    ]);

    // Remove item & submit
    await wrapper.find('[data-testid="quick-amount-remove-0"]').trigger("click");
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        payment_quick_amounts: [25.5, 50, 100, 500],
        payment_custom_amount_enabled: false,
      }),
    );

    // Reset default restores [10, 50, 100, 500]
    await wrapper.find('[data-testid="quick-amount-reset-btn"]').trigger("click");
    expect(wrapper.findAll('[data-testid^="quick-amount-chip-"]').map((el) => el.text().trim())).toEqual([
      "10",
      "50",
      "100",
      "500",
    ]);
  });

  it("preserves explicit empty quick_amounts when custom amount is enabled and blocks saving empty list when disabled", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      payment_quick_amounts: [],
      payment_custom_amount_enabled: true,
    });
    const wrapper = mountView();
    await flushPromises();

    await wrapper.find("#settings-tab-payment").trigger("click");
    await flushPromises();

    const customToggle = wrapper.find<HTMLInputElement>('[data-testid="toggle-payment-custom-amount-enabled"]');
    expect(customToggle.element.checked).toBe(true);
    expect(wrapper.find('[data-testid="quick-amounts-empty"]').exists()).toBe(true);

    // Disable custom amount while quick amounts list is empty -> save must be blocked
    await customToggle.setValue(false);
    await flushPromises();
    expect(wrapper.find('[data-testid="quick-amount-error"]').text()).toBe(
      "admin.settings.payment.quickAmountRequiredWhenCustomDisabled",
    );

    updateSettings.mockClear();
    showError.mockClear();
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).not.toHaveBeenCalled();
    expect(showError).toHaveBeenCalledWith(
      "admin.settings.payment.quickAmountRequiredWhenCustomDisabled",
    );

    // Re-enable custom amount -> empty array is allowed and submitted as []
    await customToggle.setValue(true);
    await wrapper.find("form").trigger("submit.prevent");
    await flushPromises();

    expect(updateSettings).toHaveBeenCalledWith(
      expect.objectContaining({
        payment_quick_amounts: [],
        payment_custom_amount_enabled: true,
      }),
    );
  });

  it("prevents removing the last quick amount while custom amount is disabled", async () => {
    getSettings.mockResolvedValueOnce({
      ...baseSettingsResponse,
      payment_quick_amounts: [50],
      payment_custom_amount_enabled: false,
    });
    const wrapper = mountView();
    await flushPromises();

    await wrapper.find("#settings-tab-payment").trigger("click");
    await flushPromises();

    await wrapper.find('[data-testid="quick-amount-remove-0"]').trigger("click");
    expect(wrapper.findAll('[data-testid^="quick-amount-chip-"]').map((el) => el.text().trim())).toEqual(["50"]);
    expect(wrapper.find('[data-testid="quick-amount-error"]').text()).toBe(
      "admin.settings.payment.quickAmountRequiredWhenCustomDisabled",
    );
  });
});
