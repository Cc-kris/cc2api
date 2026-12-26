import { mount } from "@vue/test-utils";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createI18n } from "vue-i18n";
import SubscriptionPlanCard from "../SubscriptionPlanCard.vue";

const i18n = createI18n({
  legacy: false,
  locale: "en",
  fallbackWarn: false,
  missingWarn: false,
  messages: {
    en: {
      payment: {
        days: "days",
        models: "Models",
        planCard: {
          quota: "Quota",
          rate: "Rate",
          unlimited: "Unlimited",
          peakRate: "Peak rate",
        },
        subscribeNow: "Subscribe now",
      },
      groups: {
        peakRate: "Peak {multiplier}x · {start}–{end}",
        peakRateActive: "Peak now {multiplier}x · {start}–{end}",
        peakRateTimezone: "Server local time",
      },
    },
  },
});

const mountPlanCard = (groupPlatform: string, peak: Record<string, unknown> = {}) =>
  mount(SubscriptionPlanCard, {
    props: {
      plan: {
        id: 1,
        group_id: 10,
        group_platform: groupPlatform,
        name: "Pro",
        price: 10,
        amount: 1000,
        features: [],
        rate_multiplier: 1,
        validity_days: 30,
        validity_unit: "day",
        supported_model_scopes: ["claude", "gemini_text", "gemini_image"],
        is_active: true,
        ...peak,
      },
    },
    global: { plugins: [i18n] },
  });

describe("SubscriptionPlanCard", () => {
  it("does not show Antigravity model scopes for OpenAI plans", () => {
    const text = mountPlanCard("openai").text();

    expect(text).not.toContain("Claude");
    expect(text).not.toContain("Gemini");
    expect(text).not.toContain("Imagen");
  });

  it("shows model scopes for Antigravity plans", () => {
    const text = mountPlanCard("antigravity").text();

    expect(text).toContain("Claude");
    expect(text).toContain("Gemini");
    expect(text).toContain("Imagen");
  });
});

// V09-R07 / AC17：订阅卡必须展示高峰时段、倍率与服务器时区口径。
describe("SubscriptionPlanCard peak-rate disclosure", () => {
  const peak = {
    peak_rate_enabled: true,
    peak_start: "14:00",
    peak_end: "18:00",
    peak_rate_multiplier: 1.5,
  };

  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date(2026, 0, 1, 15, 0));
  });
  afterEach(() => {
    vi.useRealTimers();
  });

  it("shows the window and multiplier together with the timezone hint", () => {
    const wrapper = mountPlanCard("openai", peak);
    const text = wrapper.text();
    expect(text).toContain("Peak rate");
    expect(text).toContain("Peak now 1.5x · 14:00–18:00");
    expect(wrapper.find('[title="Server local time"]').exists()).toBe(true);
  });

  it("uses the passive wording outside the window", () => {
    vi.setSystemTime(new Date(2026, 0, 1, 19, 0));
    const text = mountPlanCard("openai", peak).text();
    expect(text).toContain("Peak 1.5x · 14:00–18:00");
    expect(text).not.toContain("Peak now");
  });

  it("renders nothing when the feature is disabled or the multiplier is degenerate", () => {
    expect(mountPlanCard("openai").text()).not.toContain("Peak");
    expect(mountPlanCard("openai", { ...peak, peak_rate_enabled: false }).text()).not.toContain("Peak");
    expect(mountPlanCard("openai", { ...peak, peak_rate_multiplier: 1 }).text()).not.toContain("Peak");
  });

  it("renders currency symbol based on plan currency with blank fallback to USD", () => {
    expect(mountPlanCard("openai", { currency: "CNY", original_price: 20 }).text()).toContain("¥");
    expect(mountPlanCard("openai", { currency: "EUR", original_price: 20 }).text()).toContain("€");
    expect(mountPlanCard("openai", { currency: "", original_price: 20 }).text()).toContain("$");
  });
});
