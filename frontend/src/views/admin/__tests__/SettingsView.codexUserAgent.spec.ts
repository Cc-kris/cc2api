import { beforeEach, describe, expect, it, vi } from "vitest";
import { defineComponent, h } from "vue";
import { flushPromises, mount } from "@vue/test-utils";
import { createI18n } from "vue-i18n";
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
  extractI18nErrorMessage: () => "error",
}));

const AppLayoutStub = { template: "<div><slot /></div>" };
const SelectStub = defineComponent({
  props: {
    modelValue: { type: [String, Number, Boolean, null], default: "" },
    options: { type: Array, default: () => [] },
  },
  emits: ["update:modelValue", "change"],
  setup(props, { emit }) {
    return () =>
      h(
        "select",
        {
          class: "select-stub",
          value: props.modelValue ?? "",
          onChange: (event: Event) => emit("update:modelValue", (event.target as HTMLSelectElement).value),
        },
        (props.options as Array<Record<string, unknown>>).map((option) =>
          h(
            "option",
            { key: String(option.value ?? ""), value: option.value as string },
            String(option.label ?? ""),
          ),
        ),
      );
  },
});
// Mirrors the real Toggle's switch semantics while keeping the element
// distinguishable from the module's plain checkboxes.
const ToggleStub = defineComponent({
  props: { modelValue: { type: Boolean, default: false } },
  emits: ["update:modelValue"],
  setup(props, { emit }) {
    return () =>
      h("button", {
        type: "button",
        role: "switch",
        class: "toggle-stub",
        "aria-checked": String(props.modelValue),
        onClick: () => emit("update:modelValue", !props.modelValue),
      });
  },
});

const baseSettingsResponse = {
  registration_enabled: true,
  registration_email_suffix_whitelist: [],
  default_balance: 0,
  default_concurrency: 1,
  default_subscriptions: [],
  site_name: "Sub2API",
  table_default_page_size: 20,
  table_page_size_options: [10, 20, 50, 100],
  frontend_url: "",
  antigravity_user_agent_version: "",
  openai_codex_user_agent: "",
  openai_codex_client_version: "",
  openai_codex_client_version_synced: "",
  openai_codex_version_auto_sync_enabled: true,
  grok_default_text_model: "grok-4.6",
  grok_cross_client_model_map_enabled: false,
  grok_default_base_url_mode: "cli",
  payment_load_balance_strategy: "round-robin",
  account_scheduling_thresholds: {},
  balance_low_notify_excluded_user_ids: [],
  default_platform_quotas: {},
};

function messagesFor(locale: "en" | "zh") {
  const messages = locale === "en" ? en : zh;
  return (messages as Record<string, any>).admin.settings.gatewayForwarding as Record<string, string>;
}

function mountView(locale: "en" | "zh") {
  const i18n = createI18n({ legacy: false, locale, messages: { en, zh }, missingWarn: false });
  return {
    i18n,
    wrapper: mount(SettingsView, {
      global: {
        plugins: [i18n],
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
          ImageUpload: true,
          BackupSettings: true,
          AdminAccessKeysSettings: true,
          RegistrationEmailBlacklistEditor: true,
          TotpStepUpDialog: true,
        },
      },
    }),
  };
}

function findInputByPlaceholder(wrapper: ReturnType<typeof mountView>["wrapper"], placeholder: string) {
  return wrapper.findAll("input").find((input) => input.attributes("placeholder") === placeholder);
}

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

  getSettings.mockResolvedValue({ ...baseSettingsResponse });
  updateSettings.mockImplementation(async (payload) => ({ ...baseSettingsResponse, ...payload }));
  getWebSearchEmulationConfig.mockResolvedValue({ enabled: false, providers: [] });
  updateWebSearchEmulationConfig.mockResolvedValue({ enabled: false, providers: [] });
  getAdminApiKey.mockResolvedValue({ exists: false, masked_key: "" });
  getOverloadCooldownSettings.mockResolvedValue({});
  getRateLimit429CooldownSettings.mockResolvedValue({});
  updateRateLimit429CooldownSettings.mockResolvedValue({});
  getPanelRateLimitSettings.mockResolvedValue({});
  updatePanelRateLimitSettings.mockResolvedValue({});
  getStreamTimeoutSettings.mockResolvedValue({});
  getRectifierSettings.mockResolvedValue({});
  getBetaPolicySettings.mockResolvedValue({});
  getGroups.mockResolvedValue([]);
  listProxies.mockResolvedValue({ items: [] });
  getProviders.mockResolvedValue({ data: [] });
});

describe("SettingsView Codex User-Agent panel", () => {
  it.each(["en", "zh"] as const)(
    "renders the UA input placeholder from the %s locale catalog",
    async (locale) => {
      const { wrapper } = mountView(locale);
      try {
        await flushPromises();
        const placeholder = messagesFor(locale).openaiCodexUserAgentPlaceholder;
        const input = findInputByPlaceholder(wrapper, placeholder);
        expect(input, `placeholder ${placeholder}`).toBeDefined();
        expect(input!.element.value).toBe("");
        if (locale === "en") {
          expect(input!.attributes("placeholder")).toContain("codex-tui/0.146.1");
        }
      } finally {
        wrapper.unmount();
      }
    },
  );

  it.each([
    { locale: "en" as const, leading: /leading and trailing version declarations/i, sync: /synchroni[sz]ed to the version below/i },
    { locale: "zh" as const, leading: /首段和尾部/, sync: /版本号同步覆盖/ },
  ])(
    "renders the UA hint with leading/trailing version sync semantics ($locale)",
    async ({ locale, leading, sync }) => {
      const { wrapper } = mountView(locale);
      try {
        await flushPromises();
        const placeholder = messagesFor(locale).openaiCodexUserAgentPlaceholder;
        const input = findInputByPlaceholder(wrapper, placeholder);
        expect(input).toBeDefined();
        const hint = input!.element.parentElement?.querySelector("p");
        expect(hint).not.toBeNull();
        const hintText = hint!.textContent ?? "";
        expect(hintText).toMatch(leading);
        expect(hintText).toMatch(sync);
      } finally {
        wrapper.unmount();
      }
    },
  );

  it("submits the entered UA as openai_codex_user_agent and an empty string after clearing", async () => {
    const { wrapper } = mountView("en");
    try {
      await flushPromises();
      const placeholder = messagesFor("en").openaiCodexUserAgentPlaceholder;
      const input = findInputByPlaceholder(wrapper, placeholder)!;
      const custom =
        "codex-tui/0.147.0 (Macintosh; arm64) Apple_Terminal (codex-tui; 0.147.0)";

      await input.setValue(custom);
      await wrapper.find("form").trigger("submit.prevent");
      await flushPromises();
      expect(updateSettings).toHaveBeenCalledTimes(1);
      expect(updateSettings.mock.calls[0]?.[0].openai_codex_user_agent).toBe(custom);

      await input.setValue("");
      await wrapper.find("form").trigger("submit.prevent");
      await flushPromises();
      expect(updateSettings).toHaveBeenCalledTimes(2);
      expect(updateSettings.mock.calls[1]?.[0].openai_codex_user_agent).toBe("");
    } finally {
      wrapper.unmount();
    }
  });

  it("shows the client-version auto-sync switch in the same panel and toggles it", async () => {
    const { i18n, wrapper } = mountView("en");
    try {
      await flushPromises();
      const autoSyncLabel = wrapper
        .findAll("label")
        .find((label) => label.text().includes(i18n.global.t("admin.settings.gatewayForwarding.openaiCodexVersionAutoSync")));
      expect(autoSyncLabel, "auto-sync label").toBeDefined();
      // label -> .min-w-0 wrapper -> flex row that also hosts the switch
      const row = autoSyncLabel!.element.parentElement?.parentElement;
      expect(row).toBeTruthy();
      const toggle = row!.querySelector<HTMLButtonElement>('button[role="switch"]');
      expect(toggle).not.toBeNull();
      expect(toggle!.getAttribute("aria-checked")).toBe("true");

      toggle!.click();
      await flushPromises();
      expect(row!.querySelector<HTMLButtonElement>('button[role="switch"]')!.getAttribute("aria-checked")).toBe("false");

      await wrapper.find("form").trigger("submit.prevent");
      await flushPromises();
      expect(updateSettings).toHaveBeenCalledTimes(1);
      expect(updateSettings.mock.calls[0]?.[0].openai_codex_version_auto_sync_enabled).toBe(false);
    } finally {
      wrapper.unmount();
    }
  });
});
