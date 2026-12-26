import { mount } from "@vue/test-utils";
import { describe, expect, it, vi } from "vitest";

import ModelTagInput from "../ModelTagInput.vue";

vi.mock("vue-i18n", async () => {
  const actual = await vi.importActual<typeof import("vue-i18n")>("vue-i18n");
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, fallback?: string) => fallback ?? key }),
  };
});

describe("ModelTagInput keyboard handling", () => {
  const mountInput = (models: string[] = []) =>
    mount(ModelTagInput, { props: { models, platform: "openai" } });

  it("does not commit Enter pressed during IME composition", async () => {
    const wrapper = mountInput();
    const input = wrapper.get("input");
    await input.setValue("gpt-4o");
    await input.trigger("keydown", { key: "Enter", isComposing: true });
    expect(wrapper.emitted("update:models")).toBeUndefined();
    expect(wrapper.vm.$el.querySelector("input")!.value).toBe("gpt-4o");
  });

  it("commits Enter when not composing", async () => {
    const wrapper = mountInput();
    const input = wrapper.get("input");
    await input.setValue("gpt-4o");
    await input.trigger("keydown", { key: "Enter" });
    expect(wrapper.emitted("update:models")?.[0]).toEqual([["gpt-4o"]]);
  });

  it("lets Tab move focus when the input is empty", async () => {
    const wrapper = mountInput(["a"]);
    const input = wrapper.get("input");
    const ev = new KeyboardEvent("keydown", { key: "Tab", cancelable: true, bubbles: true });
    input.element.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(false);
    expect(wrapper.emitted("update:models")).toBeUndefined();
  });

  it("commits and prevents default on Tab when the input has text", async () => {
    const wrapper = mountInput();
    const input = wrapper.get("input");
    await input.setValue("gpt-4o");
    const ev = new KeyboardEvent("keydown", { key: "Tab", cancelable: true, bubbles: true });
    input.element.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(wrapper.emitted("update:models")?.[0]).toEqual([["gpt-4o"]]);
  });
});
